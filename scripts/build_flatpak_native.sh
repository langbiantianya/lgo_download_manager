#!/bin/bash
#
# scripts/build_flatpak_native.sh
#
# lgo_download_manager (LGDM) 的**原生架构** Flatpak 打包脚本:在当前机器自己的
# 架构上编译并出单个 .flatpak,不做任何交叉编译。
#
# 用法:
#   ./scripts/build_flatpak_native.sh                     # 在本机架构上出包
#   ./scripts/build_flatpak_native.sh --arch=aarch64      # 只能在 aarch64 机器上跑
#   ./scripts/build_flatpak_native.sh --skip-build        # 复用已有业务/UI/引擎二进制
#   ./scripts/build_flatpak_native.sh --install           # 出包后装进用户安装
#   ./scripts/build_flatpak_native.sh --version=v1.0.0
#
# 产物:
#   dist/lgdm-<版本>-<架构>.flatpak        安装包(flatpak install <文件>)
#   bin/lgo_download_manager-<架构>        业务进程
#   bin/lgdm-ui-<架构>                     独立 UI 进程
#   bin/lgdm-engine-<架构>                 独立下载引擎进程
#   dist/flatpak/<架构>/{build-dir,repo,state}/   flatpak-builder 的构建目录/仓库/缓存
#   dist/flatpak/<架构>/sysroot/           编译用的 sysroot(指向本架构的 flatpak SDK)
#
# 与 scripts/build_flatpak.sh 的区别 —— 后者可在 x86_64 上用 qemu-user-static +
# gcc-aarch64-linux-gnu 交叉出 aarch64 包;本脚本只出**当前 CPU 架构**的包,并要求
# --arch 与宿主架构一致,交叉编译相关的分支(qemu/binfmt 检查、三元组交叉编译器、
# 多架构循环)全部去掉:
#   - CI 的 ubuntu-24.04 是原生 amd64、ubuntu-24.04-arm 是原生 arm64,没必要求助
#     模拟器;
#   - 原生构建下 cgo 直接用宿主的 gcc/aarch64 本机 GCC,不再需要交叉工具链;
#   - 架构仍然显式传入并在运行时校验:runner 贴错标签会在第一秒报错,而不是
#     安静地出一个架构不符的包。
#
# 注意:**SDK sysroot 这一层不是交叉编译的产物,原生构建也需要**。二进制必须
# 链接它要运行的那个 flatpak runtime 的 libc/GL/X11,而不是宿主的同名库;详见
# prepare_toolchain 的注释。
#
# 依赖:
#   flatpak、flatpak-builder,以及宿主架构的 SDK/runtime:
#     flatpak install --user --arch=<架构> flathub org.gnome.Sdk//51 org.gnome.Platform//51
#   (runtime / sdk / 版本号都取自 manifest,换 runtime 时这条命令跟着换)
#   宿主 C 工具链(gcc 或 cc;Fyne 的 GL 绑定是 cgo)。

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

MANIFEST="${REPO_ROOT}/org.langbiantianya.LGDM.yml"
APP_ID="org.langbiantianya.LGDM"
BRANCH="stable"
BIN_NAME="lgo_download_manager"
UI_BIN_NAME="lgdm-ui"
ENGINE_BIN_NAME="lgdm-engine"
DIST_DIR="${REPO_ROOT}/dist"

ARCH_ARG=""
CC_ARG=""
SKIP_BUILD=false
DO_INSTALL=false
VERSION_OVERRIDE=""

# 颜色输出(与 scripts/ 下其它脚本保持一致)
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_ok()   { echo -e "${GREEN}[OK]${NC} $1"; }
log_step() { echo -e "${YELLOW}[..]${NC} $1"; }
log_warn() { echo -e "${YELLOW}[!!]${NC} $1"; }
die()      { echo -e "${RED}[FAIL]${NC} $1" >&2; exit 1; }

usage() {
    sed -n '3,39p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)      usage; exit 0 ;;
        --arch)         ARCH_ARG="${2:-}"; shift 2 ;;
        --arch=*)       ARCH_ARG="${1#*=}"; shift ;;
        --cc)           CC_ARG="${2:-}"; shift 2 ;;
        --cc=*)         CC_ARG="${1#*=}"; shift ;;
        --skip-build)   SKIP_BUILD=true; shift ;;
        --install)      DO_INSTALL=true; shift ;;
        --version)      VERSION_OVERRIDE="${2:-}"; shift 2 ;;
        --version=*)    VERSION_OVERRIDE="${1#*=}"; shift ;;
        *)              die "未知参数: $1(用 --help 看用法)" ;;
    esac
done

# ---------------------------------------------------------------------------
# 基础工具
# ---------------------------------------------------------------------------

require_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "缺少命令 $1${2:+:$2}"
}

# manifest 是 runtime/sdk 的唯一来源,不在这里重复写死一遍版本号。
manifest_value() {
    sed -n "s/^$1:[[:space:]]*//p" "$MANIFEST" | head -n 1 | tr -d "'\""
}

# 把用户写的架构名收敛成 flatpak 的规范名。
canonical_arch() {
    case "$1" in
        x86_64|amd64|x64) echo "x86_64" ;;
        aarch64|arm64)    echo "aarch64" ;;
        *)                die "不支持的架构: $1(目前只支持 x86_64 / aarch64)" ;;
    esac
}

goarch_of() {
    case "$1" in
        x86_64)  echo "amd64" ;;
        aarch64) echo "arm64" ;;
    esac
}

# GNU 三元组:sysroot 里的多架构库目录名用它(交叉编译器已不需要)。
triplet_of() {
    case "$1" in
        x86_64)  echo "x86_64-linux-gnu" ;;
        aarch64) echo "aarch64-linux-gnu" ;;
    esac
}

# host_needs_asneeded <cc>
#   宿主编译器链接时是否会追加 -latomic_asneeded / -lgcc_s_asneeded。
#
#   只有 Fedora 的 gcc 打了这个 spec 补丁;Debian/Ubuntu 的 gcc、以及 clang,
#   都不会。判定方式是问 gcc 自己认不认识这两个名字:gcc -print-file-name=
#   找不到时**原样回显**文件名,找得到则回显 libdir 下的真实路径。
host_needs_asneeded() {
    local cc="$1" name
    for name in libatomic_asneeded.so libgcc_s_asneeded.so; do
        [[ "$("$cc" -print-file-name="$name" 2>/dev/null)" != "$name" ]] && return 0
    done
    return 1
}

# 二进制架构:优先用 readelf 读 ELF 头里的 Machine 字段——file 的输出里带
# 解释器路径(如 /lib64/ld-linux-x86-64.so.2),按关键字匹配会把 aarch64 的
# 二进制误判成 x86_64;没有 readelf 时退回 file,并且只看前两个逗号分段。
binary_arch() {
    local m
    if command -v readelf >/dev/null 2>&1; then
        # LC_ALL=C:readelf/file 的输出会随本地化改变(标签被翻译),英文标签才稳。
        m="$(LC_ALL=C readelf -h "$1" 2>/dev/null | sed -n 's/^[[:space:]]*Machine:[[:space:]]*//p')"
        case "$m" in
            *X86-64*)  echo x86_64; return ;;
            *AArch64*) echo aarch64; return ;;
            "")        : ;;   # 读不出(不是 ELF?),退回 file
            *)         echo unknown; return ;;
        esac
    fi
    case "$(LC_ALL=C file -b "$1" 2>/dev/null | cut -d, -f1-2)" in
        *x86-64*)  echo x86_64 ;;
        *aarch64*) echo aarch64 ;;
        *)         echo unknown ;;
    esac
}

build_version() {
    if [[ -n "$VERSION_OVERRIDE" ]]; then
        echo "$VERSION_OVERRIDE"
        return
    fi
    local v
    v="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null)" || v=""
    echo "${v:-0.0.0-dev}"
}

# ---------------------------------------------------------------------------
# sysroot / 编译器
# ---------------------------------------------------------------------------

# prepare_toolchain <arch> <real-cc>
#   生成 <dist>/flatpak/<arch>/sysroot(该架构 flatpak SDK 的 Sysroot 视图)
#   与 CC 包装脚本,并回显编译要用的 CC。
#
# 为什么用 flatpak SDK 当 sysroot(原生构建同样如此):
#   - 它就是要运行的 runtime 的开发版,头文件/库/glibc 版本天然对齐
#     (拿宿主的 X11/GL 开发包编译会链接到与 runtime 不同的库版本);
#   - Fyne 的 cgo 依赖(glfw 内嵌 C 源码 + GL/EGL/X11/Xcursor/wayland/xkbcommon)
#     的头、库、pkg-config 文件都在 SDK 里,不需要额外装 -devel 包。
#
# 为什么不直接 gcc --sysroot=<SDK>:
#   flatpak runtime 的 files/ 就是沙箱根(/usr 是符号链接),与 gcc 期望的
#   普通 sysroot 布局不同;而且 SDK 里 libc.so/libm.so 这类是 ld 脚本,里面写的是
#   沙箱内的绝对路径 /usr/lib/... —— 加 --sysroot 反而会被 ld 再拼一次前缀。
#   所以这里搭一个"显式路径"的 sysroot 视图:
#     usr/include -> SDK/include            (头文件,含多架构子目录)
#     usr/lib/... -> SDK 库的符号链接;ld 脚本按 SDK 绝对路径改写
#   再由 CC 包装脚本把 -isystem/-idirafter/-B/-L 指过来。
prepare_toolchain() {
    local arch="$1" real_cc="$2" real_cxx="$3"
    local sdk_dir triplet sdk_lib shim shim_lib wrapper cxx_wrapper b f needs_asneeded=0
    # 见 host_needs_asneeded 的说明:只有 Fedora 的 gcc 需要这两个垫片。
    if host_needs_asneeded "$real_cc"; then
        needs_asneeded=1
    fi
    sdk_dir="$(flatpak info --show-location "runtime/${SDK_NAME}/${arch}/${SDK_BRANCH}")/files"
    [[ -d "$sdk_dir" ]] || die "找不到 ${arch} 的 SDK 目录: $sdk_dir"
    triplet="$(triplet_of "$arch")"
    sdk_lib="${sdk_dir}/lib/${triplet}"
    [[ -d "$sdk_lib" ]] || die "${arch} 的 SDK 里没有 ${triplet} 库目录: $sdk_lib"

    shim="${DIST_DIR}/flatpak/${arch}/sysroot"
    rm -rf "$shim"
    mkdir -p "${shim}/usr"
    ln -s "${sdk_dir}/include" "${shim}/usr/include"
    ln -s "${sdk_dir}/share" "${shim}/usr/share"
    shim_lib="${shim}/usr/lib/${triplet}"
    mkdir -p "$shim_lib"
    # SDK 的 lib/ 下除多架构目录外的内容(如 pkgconfig、扩展)一并链过来,
    # 免得 .pc 里指向 /usr/lib 的路径落空。
    for f in "${sdk_dir}/lib"/*; do
        b="$(basename "$f")"
        [[ "$b" == "$triplet" ]] && continue
        ln -s "$f" "${shim}/usr/lib/${b}"
    done
    for f in "${sdk_lib}"/*; do
        b="$(basename "$f")"
        # 宿主不需要垫片时,连 SDK 里可能自带的同名文本 ld 脚本也不放进视图。
        [[ "$needs_asneeded" == 0 && "$b" == *_asneeded.so ]] && continue
        # 符号链接(真正的 .so.N / .a)直接照链;ld 脚本按 SDK 绝对路径改写。
        # 用管道而不是 $(...):这些文件是二进制的,命令替换会因 NUL 刷一堆告警。
        if [[ -f "$f" && ! -L "$f" ]] && head -c 200 "$f" 2>/dev/null | grep -q 'GNU ld script'; then
            sed -E "s@([[:space:](])/(usr/)?@\1${sdk_dir}/@g" "$f" > "${shim_lib}/${b}"
        else
            ln -s "$f" "${shim_lib}/${b}"
        fi
    done

    # Fedora 的 gcc spec 链接时会追加 -latomic_asneeded / -lgcc_s_asneeded:
    # 这两个名字的文件只存在于 Fedora **本机** gcc 的 libdir 里,SDK 里没有,
    # 缺了就直接以 "ld: 找不到 -latomic_asneeded" 收场(实测踩到)。
    # 按 Fedora 同样的写法补上:只在真正需要时才加 DT_NEEDED。
    # 只在宿主 gcc 真的会追加这两个 -l 时才生成;否则生成的文件会被 Go 的
    # 链接输入校验当成 .so 去读,发现是文本 ld 脚本就报 "unrecognized binary format"。
    if [[ "$needs_asneeded" == 1 ]]; then
        if [[ ! -e "${shim_lib}/libatomic_asneeded.so" && -e "${sdk_lib}/libatomic.so" ]]; then
            printf '/* GNU ld script\n   Add DT_NEEDED entry for -latomic only if needed.  */\nINPUT ( AS_NEEDED ( -latomic ) )\n' \
                > "${shim_lib}/libatomic_asneeded.so"
        fi
        if [[ ! -e "${shim_lib}/libgcc_s_asneeded.so" && -e "${sdk_lib}/libgcc_s.so" ]]; then
            printf '/* GNU ld script\n   Add DT_NEEDED entry for -lgcc_s only if needed.  */\nINPUT ( AS_NEEDED ( -lgcc_s ) )\n' \
                > "${shim_lib}/libgcc_s_asneeded.so"
        fi
    fi

    wrapper="${DIST_DIR}/flatpak/${arch}/cc-${arch}.sh"
    # 生成脚本里给路径加引号:仓库路径带空格时也能用。
    cat > "$wrapper" <<EOF
#!/bin/sh
# 由 scripts/build_flatpak_native.sh 生成,勿手工改:把编译目标指向本架构 flatpak SDK。
#   -isystem/-idirafter 头文件(后者是多架构目录,bits/、asm/ 在这里)
#   -B                  crt1.o/crti.o/crtn.o 等启动文件
#   -L                  库(其中 libc.so/libm.so 是上面改写过的 ld 脚本,
#                       原始脚本里的 /usr/... 只能在这个视图里解析)
#   -rpath-link         间接依赖(X11/GL/wayland 自己依赖的 libxcb/libXext/libffi…)
#                       去哪找;不给的话 ld 会报一堆 undefined reference
exec "${real_cc}" \
    -isystem "${shim}/usr/include" \
    -idirafter "${shim}/usr/include/${triplet}" \
    -B"${shim}/usr/lib/${triplet}/" \
    -L"${shim}/usr/lib/${triplet}" \
    -Wl,-rpath-link,"${shim}/usr/lib/${triplet}" \
    "\$@"
EOF
    chmod +x "$wrapper"

    # C++ 包装脚本:同样的 sysroot 参数,只是换成 C++ 编译器。
    #
    # 为什么必须单独一个:BT 的 uTP 传输层是 C++ 源码(anacrolix/go-libutp),
    # Go 用 CXX 编 .cpp,并且在依赖里有 .cpp 时把 CXX 当作整个二进制的外部
    # 链接器(cmd/go/internal/work/gc.go 的 ld())。CXX 必须是**真正的 C++
    # driver** —— 不能拿 gcc 顶替:链接阶段输入只有 .o 文件,gcc 会按 C 处理,
    # 不会自动带上 libstdc++。
    #
    # 也不能用宿主 PATH 上的 g++:那样 C++ 头文件与 libstdc++ 会来自宿主,
    # 而不是目标 runtime 的 SDK —— 编出来的二进制可能要求比 runtime 更新的
    # libstdc++,在沙箱里起不来。
    cxx_wrapper="${DIST_DIR}/flatpak/${arch}/cxx-${arch}.sh"
    cat > "$cxx_wrapper" <<EOF
#!/bin/sh
# 由 scripts/build_flatpak_native.sh 生成,勿手工改:C++ 版,参数与 cc-${arch}.sh 相同。
exec "${real_cxx}" \
    -isystem "${shim}/usr/include" \
    -idirafter "${shim}/usr/include/${triplet}" \
    -B"${shim}/usr/lib/${triplet}/" \
    -L"${shim}/usr/lib/${triplet}" \
    -Wl,-rpath-link,"${shim}/usr/lib/${triplet}" \
    "\$@"
EOF
    chmod +x "$cxx_wrapper"

    # 回显**两个**包装脚本的路径,各一行:第 1 行 CC,第 2 行 CXX。
    #
    # 为什么不能只设个全局变量:调用方是用 $(prepare_toolchain ...) 接的,
    # 那是子 shell —— 这里赋的变量在调用方看不到,只能靠回显传出去。
    echo "$wrapper"
    echo "$cxx_wrapper"
}

# pkgconfig_libdirs <shim>
#   cgo 通过 pkg-config 解析 X11/GL/wayland 的编译链接参数;但这里必须让
#   pkg-config 只看 sysroot 里的 .pc(并让它们输出的路径带上 sysroot 前缀),
#   否则会拿到宿主 /usr 的头文件与库。
pkgconfig_libdirs() {
    local shim="$1" d out=""
    for d in "${shim}/usr/lib/pkgconfig" "${shim}/usr/share/pkgconfig" "${shim}"/usr/lib/*/pkgconfig; do
        [[ -d "$d" ]] && out="${out:+${out}:}${d}"
    done
    echo "$out"
}

# 宿主的 C 编译器(原生构建,不涉及交叉编译器)。
resolve_cc() {
    if [[ -n "$CC_ARG" ]]; then
        if [[ -x "$CC_ARG" ]]; then echo "$CC_ARG"; return; fi
        if command -v "$CC_ARG" >/dev/null 2>&1; then echo "$(command -v "$CC_ARG")"; return; fi
        die "--cc 指向的编译器不可执行: $CC_ARG"
    fi
    local c
    for c in gcc cc; do
        if command -v "$c" >/dev/null 2>&1; then echo "$(command -v "$c")"; return; fi
    done
    die "找不到宿主 C 编译器(gcc/cc):Fyne 的 GL 绑定是 cgo,没有 C 工具链编不过
      Fedora:        sudo dnf install -y gcc
      Debian/Ubuntu: sudo apt install gcc"
}

# resolve_cxx <cc>:与 C 编译器配套的 **C++** 编译器。
#
# BT 的 uTP 传输层是 C++ 源码(anacrolix/go-libutp),Go 用 CXX 编 .cpp,并且在
# 依赖里有 .cpp 时把 CXX 当作整个二进制的外部链接器
# (cmd/go/internal/work/gc.go 的 ld())。CXX 必须是**真正的 C++ driver**:
# 拿 gcc 顶替不行 —— 链接阶段输入只有 .o 文件,gcc 会按 C 处理,不会自动带上
# libstdc++。而且必须与 C 编译器同工具链。
resolve_cxx() {
    local cc="$1" base dir cand c
    base="$(basename "$cc")"
    dir="$(dirname "$cc")"
    case "$base" in
        *clang)       cand="${base%clang}clang++" ;;
        *g++)         cand="$base" ;;
        *-gcc)        cand="${base%-gcc}-g++" ;;
        gcc|gcc-*)    cand="g++" ;;
        *c++)         cand="$base" ;;
        cc|cc-*)      cand="c++" ;;
        *)            cand="" ;;
    esac
    if [[ -n "$cand" && -x "${dir}/${cand}" ]]; then echo "${dir}/${cand}"; return; fi
    for c in g++ c++; do
        if [[ -x "${dir}/${c}" ]]; then echo "${dir}/${c}"; return; fi
    done
    die "找不到与 ${cc} 配套的 C++ 编译器(g++/clang++)。
      BT 的 uTP 传输层是 C++ 源码(anacrolix/go-libutp),Go 用 CXX 编 .cpp 并
      作为整个二进制的外部链接器;缺了它编不过。
      Fedora:        sudo dnf install -y gcc-c++
      Debian/Ubuntu: sudo apt install g++"
}

# ---------------------------------------------------------------------------
# 预检
# ---------------------------------------------------------------------------

require_cmd flatpak
require_cmd flatpak-builder
require_cmd file

[[ -f "$MANIFEST" ]] || die "找不到 manifest: $MANIFEST"

HOST_ARCH="$(flatpak --default-arch)"

# --arch 必须与宿主一致:本脚本是原生构建脚本,不做交叉编译。
if [[ -n "$ARCH_ARG" ]]; then
    REQUESTED="$(canonical_arch "$(echo "$ARCH_ARG" | tr -d '[:space:]')")"
    if [[ "$REQUESTED" != "$HOST_ARCH" ]]; then
        die "--arch=${REQUESTED} 与当前宿主架构 ${HOST_ARCH} 不符:本脚本是原生构建脚本,不做交叉编译。
      在 ${HOST_ARCH} 机器上请用 --arch=${HOST_ARCH},或到 ${REQUESTED} 机器 / runner 上执行。
      (要交叉出包请用 scripts/build_flatpak.sh。)"
    fi
fi
ARCH="$HOST_ARCH"

SDK_NAME="$(manifest_value sdk)"
SDK_BRANCH="$(manifest_value runtime-version)"
RUNTIME_NAME="$(manifest_value runtime)"
[[ -n "$SDK_NAME" && -n "$SDK_BRANCH" && -n "$RUNTIME_NAME" ]] ||
    die "无法从 $MANIFEST 读出 runtime / sdk / runtime-version"

# 该架构的 SDK 与运行时(构建/导出都要用)。
for ref in "runtime/${SDK_NAME}/${ARCH}/${SDK_BRANCH}" "runtime/${RUNTIME_NAME}/${ARCH}/${SDK_BRANCH}"; do
    flatpak info "$ref" >/dev/null 2>&1 || die "缺少 ${ARCH} 的构建依赖 ${ref}
      flatpak install --user --arch=${ARCH} flathub ${SDK_NAME}//${SDK_BRANCH} ${RUNTIME_NAME}//${SDK_BRANCH}
      若报「未发现用于 flathub 的远程引用」:发行版自带的 flathub 可能是**过滤过**的
      (Fedora 就是),只提供本机架构的 ref;加一个用户级未过滤远端再用它装:
        flatpak remote-add --user --if-not-exists flathub-all https://dl.flathub.org/repo/flathub.flatpakrepo
        flatpak install --user --arch=${ARCH} flathub-all ${SDK_NAME}//${SDK_BRANCH} ${RUNTIME_NAME}//${SDK_BRANCH}"
done

# 要自己编二进制时,先确认 go 存在(别编到一半才失败)。
# CGO_ENABLED=0 之后不再需要宿主 C/C++ 编译器。
# --skip-build 只复用已有二进制,不需要 go。
if ! $SKIP_BUILD; then
    require_cmd go "Flatpak 包里的二进制要在宿主机上编好(沙箱内未必能访问 module proxy)"
fi

VERSION="$(build_version)"

log_step "宿主架构 ${HOST_ARCH};构建 ${ARCH};版本 ${VERSION}"

# ---------------------------------------------------------------------------
# 编二进制 → flatpak-builder → build-bundle
# ---------------------------------------------------------------------------

BIN_PATH="${REPO_ROOT}/bin/${BIN_NAME}-${ARCH}"
UI_BIN_PATH="${REPO_ROOT}/bin/${UI_BIN_NAME}-${ARCH}"
ENGINE_BIN_PATH="${REPO_ROOT}/bin/${ENGINE_BIN_NAME}-${ARCH}"
BUILD_ROOT="${DIST_DIR}/flatpak/${ARCH}"
OUT_PATH="${DIST_DIR}/lgdm-${VERSION}-${ARCH}.flatpak"

if $SKIP_BUILD; then
    for path in "$BIN_PATH" "$UI_BIN_PATH" "$ENGINE_BIN_PATH"; do
        [[ -f "$path" ]] || die "--skip-build 指定为跳过编译,但 $path 不存在"
    done
    log_ok "复用已有二进制 $BIN_PATH、$UI_BIN_PATH、$ENGINE_BIN_PATH"
else

    COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
    DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    LDFLAGS="-s -w"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Version=${VERSION}"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Commit=${COMMIT}"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Date=${DATE}"
    UI_LDFLAGS="-s -w"

    log_step "go build → bin/${BIN_NAME}-${ARCH}, bin/${UI_BIN_NAME}-${ARCH}, bin/${ENGINE_BIN_NAME}-${ARCH}(CGO_ENABLED=0, 纯 Go)"
    mkdir -p "${REPO_ROOT}/bin"
    # 纯 Go 构建。UI 已从 Fyne 迁到 mygo:Linux 窗口通过 purego 在运行时
    # dlopen GTK4,构建期零 C 依赖;BT 的 uTP 在 cgo 关闭时自动退到纯 Go 实现
    # (anacrolix/go-utp 的构建约束)。
    #
    # 因此这里**不需要**目标 runtime 的 SDK 当 sysroot、不需要 CC/CXX 包装
    # 脚本、也不需要 libatomic_asneeded 垫片。这正是 flatpak CI 上那条
    # "unrecognized binary format" 报错的根因被彻底移除的地方。
    (
        cd "$REPO_ROOT"
        export GOOS=linux GOARCH="$(goarch_of "$ARCH")" CGO_ENABLED=0
        go build -trimpath -ldflags "$LDFLAGS" -o "$BIN_PATH" .
        go build -trimpath -ldflags "$UI_LDFLAGS" -o "$UI_BIN_PATH" ./cmd/lgdm-ui
        go build -trimpath -ldflags "$LDFLAGS" -o "$ENGINE_BIN_PATH" ./cmd/lgdm-engine
    )
    log_ok "二进制 $BIN_PATH、$UI_BIN_PATH、$ENGINE_BIN_PATH"
fi

for path in "$BIN_PATH" "$UI_BIN_PATH" "$ENGINE_BIN_PATH"; do
    actual="$(binary_arch "$path")"
    if [[ "$actual" == "unknown" ]]; then
        log_warn "识别不出 $path 的架构,跳过架构校验"
    elif [[ "$actual" != "$ARCH" ]]; then
        die "$path 的架构是 ${actual},与目标 ${ARCH} 不符;
      重新编译,或删掉 bin/ 下不匹配的旧文件"
    fi
done

rm -f "$OUT_PATH"
# 上一次构建被 Ctrl-C / kill 掉时,flatpak-builder 的 rofiles-fuse 会留下
# 悬挂挂载点与 rofiles 缓存,下次构建直接以
#   Failure spawning rofiles-fuse ... Device or resource busy / Permission denied
# 失败(实测踩到过)。这里只清理本次要用的 state 目录下的残留。
if [[ -d "${BUILD_ROOT}/state/rofiles" ]]; then
    for m in "${BUILD_ROOT}/state/rofiles"/*; do
        [[ -e "$m" ]] || continue
        command -v fusermount >/dev/null 2>&1 && fusermount -u -z "$m" 2>/dev/null || true
        rm -rf "$m" 2>/dev/null || true
    done
fi

log_step "flatpak-builder --arch=${ARCH} → ${BUILD_ROOT}"
(
    cd "$REPO_ROOT"
    flatpak-builder \
        --force-clean \
        --arch="$ARCH" \
        --repo="${BUILD_ROOT}/repo" \
        --state-dir="${BUILD_ROOT}/state" \
        "${BUILD_ROOT}/build-dir" \
        "$MANIFEST"
)

log_step "flatpak build-bundle → $OUT_PATH"
flatpak build-bundle \
    --arch="$ARCH" \
    "${BUILD_ROOT}/repo" \
    "$OUT_PATH" \
    "$APP_ID" \
    "$BRANCH"
log_ok "${ARCH} 安装包 $OUT_PATH ($(du -h "$OUT_PATH" | cut -f1))"

# ---------------------------------------------------------------------------
# 可选安装
# ---------------------------------------------------------------------------

if $DO_INSTALL; then
    log_step "flatpak install --user $OUT_PATH"
    flatpak install --user --noninteractive --assumeyes "$OUT_PATH"
    log_ok "已安装到用户安装(${APP_ID}//${BRANCH},${ARCH})"
fi

echo
echo "本次产物:"
echo "  ${OUT_PATH}"
echo
echo "安装: flatpak install --user dist/lgdm-${VERSION}-${ARCH}.flatpak"
echo "运行: flatpak run ${APP_ID}"
echo "卸载: flatpak uninstall --user ${APP_ID}"
