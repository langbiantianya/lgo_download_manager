#!/usr/bin/env python3
"""
生成远程 Web 前端的语言包。

远程前端（internal/webassets/dist/）是**自包含**的前端产物：它不依赖 Go
侧在运行时提供任何文案，静态资源目录被整体替换时不需要改后端。因此语言包
由本脚本在构建前生成到 dist/locales/ 下，随前端一起内嵌进二进制。

输入：
  locales/<lang>.json                  桌面端的 mygo 语言包（六语言，已翻译）
  internal/webassets/webi18n/<lang>.json  仅 Web 端独有的文案（手写，六语言）

输出：
  internal/webassets/dist/locales/<lang>.json

合并规则：
  - 桌面端语言包里只取**字符串**取值。mygo 还会写入 "@" 前缀的占位符元数据
    （值是对象），那是 Go 侧的插值提示，前端用不到，不带过去；
  - Web 端文案覆盖同名键，两边用同一套 key 命名空间（Web 专有的键以 "web."
    前缀开头），因此术语与桌面端完全一致；
  - 六个语言的 key 集合必须完全相同，缺一个就报错退出——少一种语言的界面
    会静默回落到源语言，是很难在测试里发现的问题。

用法：
    python3 scripts/gen_web_locales.py [--check]

    --check  只校验已生成的产物与输入是否同步，不写文件（CI 用）。
"""

import argparse
import json
import os
import sys

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DESKTOP_DIR = os.path.join(REPO, "locales")
WEB_DIR = os.path.join(REPO, "internal", "webassets", "webi18n")
OUT_DIR = os.path.join(REPO, "internal", "webassets", "dist", "locales")

LANGS = ["zh-Hans", "zh-Hant", "en", "ja", "de", "ru"]


def load_desktop(lang):
    """读取桌面端语言包，只保留字符串取值。"""
    path = os.path.join(DESKTOP_DIR, lang + ".json")
    with open(path, encoding="utf-8") as f:
        raw = json.load(f)
    return {
        k: v
        for k, v in raw.items()
        if isinstance(v, str) and not k.startswith("@")
    }


def load_web(lang):
    path = os.path.join(WEB_DIR, lang + ".json")
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def build(lang):
    merged = load_desktop(lang)
    merged.update(load_web(lang))
    merged["@@locale"] = lang
    return merged


def render(catalog):
    # ensure_ascii=False：中文/日文/俄文直接以 UTF-8 落盘，浏览器按
    # application/json 解析即可，省掉一倍的体积。
    return json.dumps(catalog, ensure_ascii=False, indent=2, sort_keys=True) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true", help="只校验同步性，不写文件")
    args = ap.parse_args()

    catalogs = {lang: build(lang) for lang in LANGS}

    # 六种语言的 key 集合必须一致。
    ref = set(catalogs[LANGS[0]])
    for lang in LANGS[1:]:
        keys = set(catalogs[lang])
        if keys != ref:
            missing = sorted(ref - keys)
            extra = sorted(keys - ref)
            sys.stderr.write(
                "gen_web_locales: 语言 %s 的 key 集合与 %s 不一致\n"
                % (lang, LANGS[0])
            )
            if missing:
                sys.stderr.write("  缺少: %s\n" % ", ".join(missing))
            if extra:
                sys.stderr.write("  多出: %s\n" % ", ".join(extra))
            return 1

    os.makedirs(OUT_DIR, exist_ok=True)
    stale = []
    for lang in LANGS:
        out_path = os.path.join(OUT_DIR, lang + ".json")
        content = render(catalogs[lang])
        if args.check:
            current = None
            if os.path.exists(out_path):
                with open(out_path, encoding="utf-8") as f:
                    current = f.read()
            if current != content:
                stale.append(lang)
            continue
        with open(out_path, "w", encoding="utf-8") as f:
            f.write(content)
        print("wrote %s" % os.path.relpath(out_path, REPO))

    if args.check:
        if stale:
            sys.stderr.write(
                "gen_web_locales: 以下语言包与输入不同步: %s\n"
                "请运行 python3 scripts/gen_web_locales.py 重新生成。\n" % ", ".join(stale)
            )
            return 1
        print("gen_web_locales: 语言包与输入同步")
    return 0


if __name__ == "__main__":
    sys.exit(main())
