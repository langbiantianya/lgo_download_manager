#!/usr/bin/env python3
"""生成 Arch Linux 软件包内使用的 .MTREE 元数据（gzip 压缩的 mtree 文本）。

用法: gen_arch_mtree.py <package-root>
输出写到 stdout，调用方重定向到 <package-root>/.MTREE。
"""

import gzip
import hashlib
import os
import stat
import sys


def mtree_escape(value: str) -> str:
    return (
        value.replace("\\", "\\\\")
        .replace(" ", "\\ ")
        .replace("\t", "\\t")
        .replace("\n", "\\n")
    )


def sha256_of(path: str) -> str:
    digest = hashlib.sha256()
    with open(path, "rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def main() -> int:
    if len(sys.argv) != 2:
        print("usage: gen_arch_mtree.py <package-root>", file=sys.stderr)
        return 2

    root = os.path.abspath(sys.argv[1])
    entries = []
    for dirpath, dirnames, filenames in os.walk(root):
        for name in dirnames + filenames:
            full = os.path.join(dirpath, name)
            rel = os.path.relpath(full, root)
            if rel == ".MTREE":
                continue
            entries.append((rel, full))
    entries.sort(key=lambda item: item[0])

    lines = [
        "#mtree\n",
        "/set type=file uid=0 gid=0 mode=644\n",
    ]
    for rel, full in entries:
        info = os.lstat(full)
        path = mtree_escape("./" + rel.replace(os.sep, "/"))
        mode = stat.S_IMODE(info.st_mode)
        stamp = f"{int(info.st_mtime)}.0"
        if stat.S_ISDIR(info.st_mode):
            lines.append(f"{path} time={stamp} mode={mode:o} type=dir\n")
        elif stat.S_ISLNK(info.st_mode):
            target = mtree_escape(os.readlink(full))
            lines.append(f"{path} time={stamp} mode={mode:o} type=link link={target}\n")
        else:
            digest = sha256_of(full)
            lines.append(
                f"{path} time={stamp} mode={mode:o} size={info.st_size} "
                f"sha256digest={digest}\n"
            )

    payload = "".join(lines).encode("utf-8")
    with gzip.GzipFile(fileobj=sys.stdout.buffer, mode="wb", mtime=0) as archive:
        archive.write(payload)
    return 0


if __name__ == "__main__":
    sys.exit(main())
