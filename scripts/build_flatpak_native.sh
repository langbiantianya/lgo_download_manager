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
#   bin/lgo_download_manager-<架构>        托盘主进程
#   bin/lgdm-ui-<架构>                     独立 UI 进程
#   bin/lgdm-engine-<架构>                 独立下载引擎进程
#   bin/lgdm-tui-<架构>                    独立终端界面（TUI）
#   dist/flatpak/<架构>/{build-dir,repo,state}/   flatpak-builder 的构建目录/仓库/缓存
#
# 与 scripts/build_flatpak.sh 的区别:后者可一次生成多个架构,跨架构时用
# qemu-user-static 执行目标架构的构建步骤;本脚本只出当前宿主架构的包,并要求
# --arch 与宿主架构一致,CI 的 ubuntu-24.04 / ubuntu-24.04-arm 直接使用。
#
# 依赖:
#   flatpak、flatpak-builder,以及宿主架构的 runtime 与 SDK:
#     flatpak install --user --arch=<架构> flathub org.gnome.Sdk//51 org.gnome.Platform//51
#   (版本号取自 manifest,换 runtime 时这条命令跟着换)
#   Go 工具链(仅构建二进制时需要;--skip-build 不需要)。
#   二进制以 CGO_ENABLED=0 纯 Go 构建,不需要 C/C++ 编译器。

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

MANIFEST="${REPO_ROOT}/org.langbiantianya.LGDM.yml"
APP_ID="org.langbiantianya.LGDM"
BRANCH="stable"
BIN_NAME="lgo_download_manager"
UI_BIN_NAME="lgdm-ui"
ENGINE_BIN_NAME="lgdm-engine"
TUI_BIN_NAME="lgdm-tui"
DIST_DIR="${REPO_ROOT}/dist"

ARCH_ARG=""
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
    sed -n '3,29p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)      usage; exit 0 ;;
        --arch)         ARCH_ARG="${2:-}"; shift 2 ;;
        --arch=*)       ARCH_ARG="${1#*=}"; shift ;;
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
TUI_BIN_PATH="${REPO_ROOT}/bin/${TUI_BIN_NAME}-${ARCH}"
BUILD_ROOT="${DIST_DIR}/flatpak/${ARCH}"
OUT_PATH="${DIST_DIR}/lgdm-${VERSION}-${ARCH}.flatpak"

if $SKIP_BUILD; then
    for path in "$BIN_PATH" "$UI_BIN_PATH" "$ENGINE_BIN_PATH" "$TUI_BIN_PATH"; do
        [[ -f "$path" ]] || die "--skip-build 指定为跳过编译,但 $path 不存在"
    done
    log_ok "复用已有二进制 $BIN_PATH、$UI_BIN_PATH、$ENGINE_BIN_PATH、$TUI_BIN_PATH"
else

    COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
    DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    LDFLAGS="-s -w"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Version=${VERSION}"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Commit=${COMMIT}"
    LDFLAGS+=" -X lgo_download_manager/internal/version.Date=${DATE}"
    UI_LDFLAGS="$LDFLAGS"

    log_step "go build → bin/${BIN_NAME}-${ARCH}, bin/${UI_BIN_NAME}-${ARCH}, bin/${ENGINE_BIN_NAME}-${ARCH}, bin/${TUI_BIN_NAME}-${ARCH}(CGO_ENABLED=0, 纯 Go)"
    mkdir -p "${REPO_ROOT}/bin"
    # 纯 Go 构建(CGO_ENABLED=0):UI 通过 purego 在运行时 dlopen GTK4,
    # BT 的 uTP 自动使用纯 Go 实现,不需要 C/C++ 工具链或 SDK sysroot。
    (
        cd "$REPO_ROOT"
        export GOOS=linux GOARCH="$(goarch_of "$ARCH")" CGO_ENABLED=0
        go build -trimpath -ldflags "$LDFLAGS" -o "$BIN_PATH" .
        go build -trimpath -ldflags "$UI_LDFLAGS" -o "$UI_BIN_PATH" ./cmd/lgdm-ui
        go build -trimpath -ldflags "$LDFLAGS" -o "$ENGINE_BIN_PATH" ./cmd/lgdm-engine
        go build -trimpath -ldflags "$LDFLAGS" -o "$TUI_BIN_PATH" ./cmd/lgdm-tui
    )
    log_ok "二进制 $BIN_PATH、$UI_BIN_PATH、$ENGINE_BIN_PATH、$TUI_BIN_PATH"
fi

for path in "$BIN_PATH" "$UI_BIN_PATH" "$ENGINE_BIN_PATH" "$TUI_BIN_PATH"; do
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
