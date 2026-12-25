#!/bin/bash
#
# scripts/package_linux.sh
#
# 构建 Linux 桌面包：.deb（apt）、.rpm 与 Arch Linux .pkg.tar.zst。
#
# 用法:
#   ./scripts/package_linux.sh --arch x86_64
#   ./scripts/package_linux.sh --arch aarch64
#   ./scripts/package_linux.sh --arch armv7
#   ./scripts/package_linux.sh --arch loong64 --world old   # 旧世界 ABI 1.0
#   ./scripts/package_linux.sh --arch loong64 --world new   # 新世界 ABI 2.0
#   ./scripts/package_linux.sh --arch x86_64 --formats deb,rpm
#   ./scripts/package_linux.sh --arch loong64 --world new --version v1.2.3
#
# 选项:
#   --arch x86_64|aarch64|armv7|loong64   目标架构（必填）
#   --world old|new                 仅 loong64：旧世界 ABI 1.0 / 新世界 ABI 2.0
#   --formats deb,rpm,arch          产物格式，默认 x86_64/aarch64/armv7/新世界为
#                                   全部三种，旧世界为 deb,rpm（Arch Linux 只有新世界）
#   --version <版本>                 覆盖 git describe 得到的版本
#   --output-dir <目录>              默认 dist/
#   --deb-arch / --rpm-arch / --archlinux-arch   覆盖安装包架构字段
#   --toolchain-url / --toolchain-tar / --toolchain-dir
#                                   仅 loong64：龙芯官方 Go 工具链来源
#
# 产物:
#   dist/lgdm-<版本>-<deb架构>[-abi<ABI>].deb
#   dist/lgdm-<版本>-<rpm架构>[-abi<ABI>].rpm
#   dist/lgdm-<版本>-1-<Arch架构>.pkg.tar.zst
#
# 架构与 ABI:
#   x86_64:  Go amd64，deb amd64，rpm x86_64，Arch x86_64
#   aarch64: Go arm64，deb arm64，rpm aarch64，Arch aarch64
#   armv7:   Go arm（GOARM=7），deb armhf，rpm armv7hl，Arch armv7h
#   loong64 old: Go loong64，deb/rpm loongarch64，ELF OBJ-v0，仅 deb/rpm
#   loong64 new: Go loong64，deb loong64，rpm loongarch64，Arch loong64，
#                ELF OBJ-v1
#
# 龙芯工具链:
#   旧世界(ABI 1.0): go1.27.5.linux-amd64.tar.gz
#     https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi1.0/go1.27.5.linux-amd64.tar.gz
#   新世界(ABI 2.0): go1.27.1.linux-amd64.tar.gz
#     https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi2.0/go1.27.1.linux-amd64.tar.gz
#   工具链本身是 linux-amd64，需要 x86_64 宿主机；下载后缓存在
#   .tools/loong64-go/<world>/。
#
# 注意:
#   - 四个二进制均以 CGO_ENABLED=0 构建；x86_64/aarch64/armv7 可用宿主机 Go 交叉编译。
#   - 新世界工具链 Go 1.27.1 低于 go.mod / mygo 的版本下限，脚本会在临时副本
#     中用宿主机 Go 生成 vendor、下调模块语言版本标注后再用龙芯工具链编译，
#     不改动工作区的 go.mod 与依赖缓存。
#   - Arch 包会生成标准 .PKGINFO、.MTREE 与 .INSTALL；旧世界不产出 Arch 包。
#
# 依赖:
#   通用: bash、tar、readelf（binutils）
#   编译: Go；loong64 使用上面的龙芯工具链（新世界还需要宿主机 Go）
#   deb:  dpkg-deb，缺失时回退到 ar + tar + xz
#   rpm:  rpmbuild（Ubuntu: sudo apt-get install -y rpm）
#   Arch: zstd、python3

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

ARCH_ARG=""
WORLD=""
FORMATS_RAW=""
VERSION_OVERRIDE=""
OUTPUT_DIR="${REPO_ROOT}/dist"
DEB_ARCH_OVERRIDE=""
RPM_ARCH_OVERRIDE=""
ARCH_PKG_ARCH_OVERRIDE=""
TOOLCHAIN_URL=""
TOOLCHAIN_TAR=""
TOOLCHAIN_DIR=""

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_ok()   { echo -e "${GREEN}[OK]${NC} $1"; }
log_step() { echo -e "${YELLOW}[..]${NC} $1"; }
die()      { echo -e "${RED}[FAIL]${NC} $1" >&2; exit 1; }

usage() {
    cat <<'EOF'
用法:
  ./scripts/package_linux.sh --arch x86_64
  ./scripts/package_linux.sh --arch aarch64
  ./scripts/package_linux.sh --arch armv7
  ./scripts/package_linux.sh --arch loong64 --world old
  ./scripts/package_linux.sh --arch loong64 --world new
  ./scripts/package_linux.sh --arch x86_64 --formats deb,rpm

选项:
  --arch x86_64|aarch64|armv7|loong64   目标架构（必填）
  --world old|new                 仅 loong64：旧世界 ABI 1.0 / 新世界 ABI 2.0
  --formats deb,rpm,arch          产物格式；默认 x86_64/aarch64/armv7/新世界为全部三种，
                                  旧世界为 deb,rpm（Arch Linux 只有新世界）
  --version <版本>                 覆盖 git describe 得到的版本
  --output-dir <目录>              默认 dist/
  --deb-arch <架构>                覆盖 deb Architecture 字段
  --rpm-arch <架构>                覆盖 rpm 目标架构
  --archlinux-arch <架构>          覆盖 Arch 包 arch 字段
  --toolchain-url <URL>            仅 loong64：下载龙芯 Go 工具链的地址
  --toolchain-tar <文件>           仅 loong64：使用本地工具链压缩包
  --toolchain-dir <目录>           仅 loong64：使用已解压的工具链目录
  -h, --help                       显示帮助
EOF
}

require_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "缺少命令 $1${2:+:$2}"
}

version_lt() {
    [[ "$1" != "$2" && "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -n 1)" == "$1" ]]
}

parse_go_version() {
    printf '%s' "$1" | sed -E 's/^go([0-9]+(\.[0-9]+){0,2}).*/\1/'
}

normalize_pkg_version() {
    local v="$1"
    v="${v#v}"
    [[ "$v" =~ ^[0-9] ]] || v="0.${v}"
    v="${v//-dirty/+dirty}"
    v="${v//-/.}"
    v="$(printf '%s' "$v" | sed 's/[^0-9A-Za-z.+~]/./g; s/\.\{2,\}/./g; s/^\.*//; s/\.*$//')"
    [[ -n "$v" ]] || v="0.0.0"
    printf '%s' "$v"
}

sanitize_distro_version() {
    local v
    v="$(printf '%s' "$1" | sed 's/[+~]/./g; s/\.\{2,\}/./g; s/^\.*//; s/\.*$//')"
    [[ -n "$v" ]] || v="0.0.0"
    printf '%s' "$v"
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)                usage; exit 0 ;;
        --arch)                   [[ $# -ge 2 ]] || die "--arch 缺少参数"; ARCH_ARG="$2"; shift 2 ;;
        --arch=*)                 ARCH_ARG="${1#*=}"; shift ;;
        --world)                  [[ $# -ge 2 ]] || die "--world 缺少参数"; WORLD="$2"; shift 2 ;;
        --world=*)                WORLD="${1#*=}"; shift ;;
        --formats)                [[ $# -ge 2 ]] || die "--formats 缺少参数"; FORMATS_RAW="$2"; shift 2 ;;
        --formats=*)              FORMATS_RAW="${1#*=}"; shift ;;
        --version)                [[ $# -ge 2 ]] || die "--version 缺少参数"; VERSION_OVERRIDE="$2"; shift 2 ;;
        --version=*)              VERSION_OVERRIDE="${1#*=}"; shift ;;
        --output-dir)             [[ $# -ge 2 ]] || die "--output-dir 缺少参数"; OUTPUT_DIR="$2"; shift 2 ;;
        --output-dir=*)           OUTPUT_DIR="${1#*=}"; shift ;;
        --deb-arch)               [[ $# -ge 2 ]] || die "--deb-arch 缺少参数"; DEB_ARCH_OVERRIDE="$2"; shift 2 ;;
        --deb-arch=*)             DEB_ARCH_OVERRIDE="${1#*=}"; shift ;;
        --rpm-arch)               [[ $# -ge 2 ]] || die "--rpm-arch 缺少参数"; RPM_ARCH_OVERRIDE="$2"; shift 2 ;;
        --rpm-arch=*)             RPM_ARCH_OVERRIDE="${1#*=}"; shift ;;
        --archlinux-arch)         [[ $# -ge 2 ]] || die "--archlinux-arch 缺少参数"; ARCH_PKG_ARCH_OVERRIDE="$2"; shift 2 ;;
        --archlinux-arch=*)       ARCH_PKG_ARCH_OVERRIDE="${1#*=}"; shift ;;
        --toolchain-url)          [[ $# -ge 2 ]] || die "--toolchain-url 缺少参数"; TOOLCHAIN_URL="$2"; shift 2 ;;
        --toolchain-url=*)        TOOLCHAIN_URL="${1#*=}"; shift ;;
        --toolchain-tar)          [[ $# -ge 2 ]] || die "--toolchain-tar 缺少参数"; TOOLCHAIN_TAR="$2"; shift 2 ;;
        --toolchain-tar=*)        TOOLCHAIN_TAR="${1#*=}"; shift ;;
        --toolchain-dir)          [[ $# -ge 2 ]] || die "--toolchain-dir 缺少参数"; TOOLCHAIN_DIR="$2"; shift 2 ;;
        --toolchain-dir=*)        TOOLCHAIN_DIR="${1#*=}"; shift ;;
        *)                        die "未知参数: $1（用 --help 看用法）" ;;
    esac
done

[[ -n "$ARCH_ARG" ]] || die "必须指定 --arch x86_64|aarch64|armv7|loong64（用 --help 看用法）"

ARCH_ARG="$(printf '%s' "$ARCH_ARG" | tr '[:upper:]' '[:lower:]')"
WORLD="$(printf '%s' "$WORLD" | tr '[:upper:]' '[:lower:]')"

LOONG=false
GOARCH=""
GOARM=""
DEB_ARCH=""
RPM_ARCH=""
ARCH_PKG_ARCH=""
WORLD_TAG=""
TARGET_LABEL=""
EXPECT_ABI_FLAG=""
case "$ARCH_ARG" in
    x86_64|amd64|x64)
        TARGET_ARCH="x86_64"
        GOARCH="amd64"
        DEB_ARCH="amd64"
        RPM_ARCH="x86_64"
        ARCH_PKG_ARCH="x86_64"
        TARGET_LABEL="x86_64"
        ;;
    aarch64|arm64)
        TARGET_ARCH="aarch64"
        GOARCH="arm64"
        DEB_ARCH="arm64"
        RPM_ARCH="aarch64"
        ARCH_PKG_ARCH="aarch64"
        TARGET_LABEL="aarch64"
        ;;
    armv7|armv7l|armhf|armv7hl|armv7h|arm)
        TARGET_ARCH="armv7"
        GOARCH="arm"
        GOARM="7"
        DEB_ARCH="armhf"
        RPM_ARCH="armv7hl"
        ARCH_PKG_ARCH="armv7h"
        TARGET_LABEL="ARMv7"
        ;;
    loong64|loongarch64)
        TARGET_ARCH="loong64"
        GOARCH="loong64"
        LOONG=true
        [[ -n "$WORLD" ]] || die "loong64 必须指定 --world old 或 --world new"
        case "$WORLD" in
            old)
                ABI="1.0"
                WORLD_TAG="abi1.0"
                TARGET_LABEL="LoongArch old world ABI 1.0"
                DEB_ARCH="loongarch64"
                RPM_ARCH="loongarch64"
                ARCH_PKG_ARCH="loong64"
                EXPECT_ABI_FLAG="OBJ-v0"
                DEFAULT_URL="https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi1.0/go1.27.5.linux-amd64.tar.gz"
                ;;
            new)
                ABI="2.0"
                WORLD_TAG="abi2.0"
                TARGET_LABEL="LoongArch new world ABI 2.0"
                DEB_ARCH="loong64"
                RPM_ARCH="loongarch64"
                ARCH_PKG_ARCH="loong64"
                EXPECT_ABI_FLAG="OBJ-v1"
                DEFAULT_URL="https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi2.0/go1.27.1.linux-amd64.tar.gz"
                ;;
            *)
                die "不支持的 --world: $WORLD（可选 old / new）"
                ;;
        esac
        ;;
    *)
        die "不支持的 --arch: $ARCH_ARG（可选 x86_64 / aarch64 / armv7 / loong64）"
        ;;
esac

if ! $LOONG && [[ -n "$WORLD" ]]; then
    die "只有 --arch loong64 支持 --world"
fi

if ! $LOONG && [[ -n "${TOOLCHAIN_URL}${TOOLCHAIN_TAR}${TOOLCHAIN_DIR}" ]]; then
    die "--toolchain-* 只能与 --arch loong64 一起使用"
fi

[[ -n "$DEB_ARCH_OVERRIDE" ]] && DEB_ARCH="$DEB_ARCH_OVERRIDE"
[[ -n "$RPM_ARCH_OVERRIDE" ]] && RPM_ARCH="$RPM_ARCH_OVERRIDE"
[[ -n "$ARCH_PKG_ARCH_OVERRIDE" ]] && ARCH_PKG_ARCH="$ARCH_PKG_ARCH_OVERRIDE"

RAW_FORMATS=()
if [[ -n "$FORMATS_RAW" ]]; then
    IFS=',' read -r -a RAW_FORMATS <<< "$FORMATS_RAW"
elif $LOONG && [[ "$WORLD" == "old" ]]; then
    RAW_FORMATS=(deb rpm)
else
    RAW_FORMATS=(deb rpm arch)
fi

FORMATS=()
declare -A FORMAT_SEEN=()
for raw_fmt in "${RAW_FORMATS[@]}"; do
    fmt="$(printf '%s' "$raw_fmt" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
    [[ -n "$fmt" ]] || continue
    case "$fmt" in
        deb)                fmt="deb" ;;
        rpm)                fmt="rpm" ;;
        arch|archlinux|pacman) fmt="arch" ;;
        *)                  die "不支持的格式: $raw_fmt（可选 deb / rpm / arch）" ;;
    esac
    if [[ -z "${FORMAT_SEEN[$fmt]:-}" ]]; then
        FORMATS+=("$fmt")
        FORMAT_SEEN[$fmt]=1
    fi
done
[[ ${#FORMATS[@]} -gt 0 ]] || die "没有可用产物格式"

HAS_DEB_FORMAT=false
HAS_RPM_FORMAT=false
HAS_ARCH_FORMAT=false
for fmt in "${FORMATS[@]}"; do
    case "$fmt" in
        deb)  HAS_DEB_FORMAT=true ;;
        rpm)  HAS_RPM_FORMAT=true ;;
        arch) HAS_ARCH_FORMAT=true ;;
    esac
done

if $HAS_ARCH_FORMAT && $LOONG && [[ "$WORLD" == "old" ]]; then
    die "旧世界 ABI 1.0 没有 Arch Linux 发行版，不支持 arch 格式（可用 --formats deb,rpm）"
fi

require_cmd tar
require_cmd readelf "binutils 提供 ELF 架构与 ABI 校验"

BUILD_DATE_EPOCH="$(date -u +%s)"
BUILD_DATE_ISO="$(date -u -d "@${BUILD_DATE_EPOCH}" '+%Y-%m-%dT%H:%M:%SZ')"
CHANGELOG_DATE="$(LC_ALL=C date -u -d "@${BUILD_DATE_EPOCH}" '+%a %b %d %Y')"

COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"

# ---------------------------------------------------------------------------
# 版本与元数据
# ---------------------------------------------------------------------------

RAW_VERSION="${VERSION_OVERRIDE:-$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)}"
[[ -n "$RAW_VERSION" ]] || RAW_VERSION="0.0.0-dev"
PKG_VERSION="$(normalize_pkg_version "$RAW_VERSION")"
RPM_VERSION="$(sanitize_distro_version "$PKG_VERSION")"
ARCH_PKGVER="$(sanitize_distro_version "$PKG_VERSION")"
RPM_RELEASE="1"
[[ -n "$WORLD_TAG" ]] && RPM_RELEASE="1.${WORLD_TAG}"

LDFLAGS="-s -w"
LDFLAGS+=" -X lgo_download_manager/internal/version.Version=${RAW_VERSION}"
LDFLAGS+=" -X lgo_download_manager/internal/version.Commit=${COMMIT}"
LDFLAGS+=" -X lgo_download_manager/internal/version.Date=${BUILD_DATE_ISO}"

MAINTAINER="langbiantianya <langbiantianya@outlook.com>"
HOMEPAGE="https://github.com/langbiantianya/lgo_download_manager"
PKG_DESC_SHORT="LGo Download Manager (${TARGET_LABEL})"
PKG_DESC_LONG="LGo Download Manager (lgdm) is a multi-protocol download manager with a native desktop UI. This package targets ${TARGET_LABEL}."

MAINTAINER_SCRIPT='#!/bin/sh
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor >/dev/null 2>&1 || true
fi
exit 0
'

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/lgdm-pkg-${TARGET_ARCH}-XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

# ---------------------------------------------------------------------------
# 工具链与源码准备
# ---------------------------------------------------------------------------

MOD_GO_VERSION="$(awk '$1 == "go" {print $2; exit}' "$REPO_ROOT/go.mod")"
[[ -n "$MOD_GO_VERSION" ]] || die "无法从 go.mod 读取 go 版本"

GO_ROOT=""
GO_BIN=""
TOOLCHAIN_VERSION=""
NEED_VENDOR=false

if $LOONG; then
    HOST_ARCH="$(uname -m)"
    [[ "$HOST_ARCH" == "x86_64" ]] ||
        die "龙芯 Go 工具链是 linux-amd64 构建，需要 x86_64 宿主机（当前: ${HOST_ARCH}）"

    if [[ -n "$TOOLCHAIN_DIR" ]]; then
        if [[ -x "$TOOLCHAIN_DIR/go/bin/go" ]]; then
            GO_ROOT="$TOOLCHAIN_DIR/go"
        elif [[ -x "$TOOLCHAIN_DIR/bin/go" ]]; then
            GO_ROOT="$TOOLCHAIN_DIR"
        else
            die "--toolchain-dir 中找不到 go/bin/go: $TOOLCHAIN_DIR"
        fi
    else
        TOOLS_ROOT="${REPO_ROOT}/.tools/loong64-go/${WORLD}"
        mkdir -p "$TOOLS_ROOT"

        TAR_PATH="$TOOLCHAIN_TAR"
        if [[ -z "$TAR_PATH" ]]; then
            URL="${TOOLCHAIN_URL:-$DEFAULT_URL}"
            TAR_PATH="${TOOLS_ROOT}/toolchain.tar.gz"
            URL_MARKER="${TOOLS_ROOT}/toolchain.url"
            if [[ -f "$TAR_PATH" && -f "$URL_MARKER" && "$(cat "$URL_MARKER" 2>/dev/null || true)" == "$URL" ]]; then
                log_ok "复用已缓存的工具链压缩包 $TAR_PATH"
            else
                require_cmd curl "下载龙芯 Go 工具链需要 curl"
                log_step "下载龙芯 Go 工具链(${TARGET_LABEL}): $URL"
                rm -f "$TAR_PATH" "${TAR_PATH}.tmp"
                curl -fL --retry 3 --retry-delay 2 -o "${TAR_PATH}.tmp" "$URL"
                mv "${TAR_PATH}.tmp" "$TAR_PATH"
                printf '%s\n' "$URL" > "$URL_MARKER"
            fi
        else
            [[ -f "$TAR_PATH" ]] || die "--toolchain-tar 指定的文件不存在: $TAR_PATH"
        fi

        if [[ ! -x "${TOOLS_ROOT}/go/bin/go" ]]; then
            log_step "解压 Go 工具链到 $TOOLS_ROOT"
            rm -rf "${TOOLS_ROOT}/go"
            tar -xzf "$TAR_PATH" -C "$TOOLS_ROOT"
        else
            log_ok "复用已解压的工具链 ${TOOLS_ROOT}/go"
        fi
        GO_ROOT="${TOOLS_ROOT}/go"
        [[ -x "${GO_ROOT}/bin/go" ]] || die "工具链解压后找不到 go/bin/go: $GO_ROOT"
    fi
    GO_BIN="${GO_ROOT}/bin/go"

    # 必须在没有 go.mod 的目录里查询，并关闭自动切换工具链，否则 Go 1.27.1 会
    # 根据当前目录 go.mod 自动下载更新的官方工具链。
    toolchain_goversion="$(cd /tmp && env GOROOT="$GO_ROOT" GOENV=off GOTOOLCHAIN=local "$GO_BIN" env GOVERSION)"
    TOOLCHAIN_VERSION="$(parse_go_version "$toolchain_goversion")"
    [[ -n "$TOOLCHAIN_VERSION" ]] || die "无法识别工具链版本: $toolchain_goversion"
    log_step "龙芯 ${TARGET_LABEL}: 工具链 Go ${TOOLCHAIN_VERSION}，go.mod 要求 Go ${MOD_GO_VERSION}"

    if version_lt "$TOOLCHAIN_VERSION" "$MOD_GO_VERSION"; then
        NEED_VENDOR=true
    fi
else
    require_cmd go "构建 ${TARGET_ARCH} 二进制需要 Go"
    GO_BIN="$(command -v go)"
    HOST_GOVERSION="$(cd /tmp && env GOENV=off GOTOOLCHAIN=local "$GO_BIN" env GOVERSION)"
    HOST_VERSION="$(parse_go_version "$HOST_GOVERSION")"
    [[ -n "$HOST_VERSION" ]] || die "无法识别宿主机 Go 版本: $HOST_GOVERSION"
    if version_lt "$HOST_VERSION" "$MOD_GO_VERSION"; then
        die "宿主机 Go ${HOST_VERSION} 低于 go.mod 要求的 ${MOD_GO_VERSION}"
    fi
    log_step "目标 ${TARGET_LABEL}，宿主机 Go ${HOST_VERSION}"
fi

BUILD_SRC="$REPO_ROOT"
MOD_FLAGS=()
if $NEED_VENDOR; then
    require_cmd go "工具链 Go ${TOOLCHAIN_VERSION} 低于 go.mod ${MOD_GO_VERSION}，需要宿主机 Go 生成 vendor"
    HOST_GO_BIN="$(command -v go)"
    HOST_GOVERSION="$(cd /tmp && env GOENV=off GOTOOLCHAIN=local "$HOST_GO_BIN" env GOVERSION)"
    HOST_VERSION="$(parse_go_version "$HOST_GOVERSION")"
    if version_lt "$HOST_VERSION" "$MOD_GO_VERSION"; then
        die "宿主机 Go ${HOST_VERSION} 低于 go.mod 要求的 ${MOD_GO_VERSION}，无法生成 vendor"
    fi

    BUILD_SRC="${WORK_DIR}/src"
    mkdir -p "$BUILD_SRC"
    log_step "复制源码到临时目录并生成 vendor（宿主机 Go ${HOST_VERSION}）"
    tar -C "$REPO_ROOT" \
        --exclude='./.git' \
        --exclude='./bin' \
        --exclude='./dist' \
        --exclude='./.tools' \
        --exclude='./.workbuddy' \
        --exclude='./.worktrees' \
        --exclude='./.superpowers' \
        --exclude='./lgom-extension' \
        -cf - . | tar -xf - -C "$BUILD_SRC"
    (
        cd "$BUILD_SRC"
        env GOENV=off GOTOOLCHAIN=local "$HOST_GO_BIN" mod vendor
    )
    sed -i "s/^go [0-9][0-9.]*$/go ${TOOLCHAIN_VERSION}/" "$BUILD_SRC/go.mod"
    sed -i "s/; go [0-9][0-9.]*/; go ${TOOLCHAIN_VERSION}/g" "$BUILD_SRC/vendor/modules.txt"
    MOD_FLAGS=(-mod=vendor)
fi

# ---------------------------------------------------------------------------
# 编译四个二进制
# ---------------------------------------------------------------------------

STAGE="$WORK_DIR/pkg"
mkdir -p "$STAGE/usr/bin" \
    "$STAGE/usr/share/applications" \
    "$STAGE/usr/share/metainfo" \
    "$STAGE/usr/share/icons/hicolor/22x22/apps" \
    "$STAGE/usr/share/icons/hicolor/32x32/apps" \
    "$STAGE/usr/share/icons/hicolor/64x64/apps" \
    "$STAGE/usr/share/doc/lgdm"

log_step "构建 GOOS=linux GOARCH=${GOARCH}（CGO_ENABLED=0，${TARGET_LABEL}）"
build_go() {
    local out="$1" pkg="$2"
    local -a goarm_env=()
    [[ -n "$GOARM" ]] && goarm_env=(GOARM="$GOARM")
    (
        cd "$BUILD_SRC"
        if $LOONG; then
            env GOENV=off GOTOOLCHAIN=local GOROOT="$GO_ROOT" \
                GOOS=linux GOARCH="$GOARCH" CGO_ENABLED=0 "${goarm_env[@]}" \
                "$GO_BIN" build "${MOD_FLAGS[@]}" -buildvcs=false -trimpath -ldflags "$LDFLAGS" -o "$out" "$pkg"
        else
            env GOENV=off GOTOOLCHAIN=local \
                GOOS=linux GOARCH="$GOARCH" CGO_ENABLED=0 "${goarm_env[@]}" \
                "$GO_BIN" build "${MOD_FLAGS[@]}" -buildvcs=false -trimpath -ldflags "$LDFLAGS" -o "$out" "$pkg"
        fi
    )
}
build_go "$STAGE/usr/bin/lgdm" .
build_go "$STAGE/usr/bin/lgdm-ui" ./cmd/lgdm-ui
build_go "$STAGE/usr/bin/lgdm-engine" ./cmd/lgdm-engine
build_go "$STAGE/usr/bin/lgdm-tui" ./cmd/lgdm-tui
chmod 0755 "$STAGE/usr/bin/"*

for bin in lgdm lgdm-ui lgdm-engine lgdm-tui; do
    path="$STAGE/usr/bin/$bin"
    header="$(LC_ALL=C readelf -h "$path")"
    case "$TARGET_ARCH" in
        x86_64)
            grep -q 'X86-64' <<<"$header" ||
                die "$bin 不是 x86_64 ELF: $(grep 'Machine:' <<<"$header")"
            ;;
        aarch64)
            grep -q 'AArch64' <<<"$header" ||
                die "$bin 不是 aarch64 ELF: $(grep 'Machine:' <<<"$header")"
            ;;
        armv7)
            grep -q 'ELF32' <<<"$header" ||
                die "$bin 不是 ELF32: $(grep 'Class:' <<<"$header")"
            grep -Eq 'Machine:[[:space:]]*ARM$' <<<"$header" ||
                die "$bin 不是 ARM ELF: $(grep 'Machine:' <<<"$header")"
            grep -q 'Version5 EABI' <<<"$header" ||
                die "$bin 不是 ARM EABI5 ELF: $(grep 'Flags:' <<<"$header")"
            ;;
        loong64)
            grep -q 'LoongArch' <<<"$header" || die "$bin 不是 LoongArch ELF"
            grep -q -- "$EXPECT_ABI_FLAG" <<<"$header" ||
                die "$bin 的 ABI 标志不是 ${EXPECT_ABI_FLAG}: $(grep 'Flags:' <<<"$header")"
            ;;
    esac
done
if $LOONG; then
    log_ok "四个二进制均为 LoongArch ELF 且 ABI 标志为 ${EXPECT_ABI_FLAG}"
else
    log_ok "四个二进制均为 ${TARGET_ARCH} ELF"
fi

# ---------------------------------------------------------------------------
# 安装包内容
# ---------------------------------------------------------------------------

sed 's|^Exec=.*|Exec=lgdm %u|' \
    "$REPO_ROOT/conf/lgo_download_manager.desktop" \
    > "$STAGE/usr/share/applications/org.langbiantianya.LGDM.desktop"
chmod 0644 "$STAGE/usr/share/applications/org.langbiantianya.LGDM.desktop"

sed 's|<binary>lgo_download_manager</binary>|<binary>lgdm</binary>|' \
    "$REPO_ROOT/flatpak/org.langbiantianya.LGDM.metainfo.xml" \
    > "$STAGE/usr/share/metainfo/org.langbiantianya.LGDM.metainfo.xml"
chmod 0644 "$STAGE/usr/share/metainfo/org.langbiantianya.LGDM.metainfo.xml"

install -m 0644 "$REPO_ROOT/internal/tray/assets/tray-22.png" "$STAGE/usr/share/icons/hicolor/22x22/apps/org.langbiantianya.LGDM.png"
install -m 0644 "$REPO_ROOT/internal/tray/assets/tray-32.png" "$STAGE/usr/share/icons/hicolor/32x32/apps/org.langbiantianya.LGDM.png"
install -m 0644 "$REPO_ROOT/internal/tray/assets/tray.png"    "$STAGE/usr/share/icons/hicolor/64x64/apps/org.langbiantianya.LGDM.png"
install -m 0644 "$REPO_ROOT/LICENSE" "$STAGE/usr/share/doc/lgdm/LICENSE"
install -m 0644 "$REPO_ROOT/README.md" "$STAGE/usr/share/doc/lgdm/README.md"

mkdir -p "$OUTPUT_DIR"
OUTPUTS=()

# ---------------------------------------------------------------------------
# .deb (apt)
# ---------------------------------------------------------------------------

build_deb() {
    local out_deb="${OUTPUT_DIR}/lgdm-${PKG_VERSION}-${DEB_ARCH}${WORLD_TAG:+-${WORLD_TAG}}.deb"
    local deb_dir="${WORK_DIR}/deb"
    rm -rf "$deb_dir"
    cp -a "$STAGE" "$deb_dir"
    mkdir -p "$deb_dir/DEBIAN"
    local installed_size
    installed_size="$(du -sk "$STAGE" | awk '{print $1}')"

    cat > "$deb_dir/DEBIAN/control" <<EOF
Package: lgdm
Version: ${PKG_VERSION}
Architecture: ${DEB_ARCH}
Maintainer: ${MAINTAINER}
Installed-Size: ${installed_size}
Section: net
Priority: optional
Homepage: ${HOMEPAGE}
Description: ${PKG_DESC_SHORT}
 ${PKG_DESC_LONG}
EOF
    printf '%s' "$MAINTAINER_SCRIPT" > "$deb_dir/DEBIAN/postinst"
    printf '%s' "$MAINTAINER_SCRIPT" > "$deb_dir/DEBIAN/postrm"
    chmod 0644 "$deb_dir/DEBIAN/control"
    chmod 0755 "$deb_dir/DEBIAN/postinst" "$deb_dir/DEBIAN/postrm"

    rm -f "$out_deb"
    if command -v dpkg-deb >/dev/null 2>&1; then
        dpkg-deb --root-owner-group -Zxz --build "$deb_dir" "$out_deb" >/dev/null
    else
        require_cmd ar "缺少 dpkg-deb 时需要 ar 手工封装 deb"
        require_cmd xz "缺少 dpkg-deb 时需要 xz 压缩 deb 数据"
        local deb_raw="${WORK_DIR}/deb-raw"
        rm -rf "$deb_raw"
        mkdir -p "$deb_raw"
        printf '2.0\n' > "$deb_raw/debian-binary"
        chmod 0755 "$deb_dir/usr/bin/"*
        chmod 0644 "$deb_dir/DEBIAN/control"
        chmod 0755 "$deb_dir/DEBIAN/postinst" "$deb_dir/DEBIAN/postrm"
        (
            cd "$deb_dir/DEBIAN"
            tar --sort=name --owner=0 --group=0 --numeric-owner -cJf "$deb_raw/control.tar.xz" .
        )
        (
            cd "$deb_dir"
            tar --sort=name --owner=0 --group=0 --numeric-owner --exclude='./DEBIAN' -cJf "$deb_raw/data.tar.xz" .
        )
        (
            cd "$deb_raw"
            ar rcD "$out_deb" debian-binary control.tar.xz data.tar.xz
        )
    fi
    OUTPUTS+=("$out_deb")
    log_ok "deb 安装包: $out_deb ($(du -h "$out_deb" | cut -f1))"
}

# ---------------------------------------------------------------------------
# .rpm
# ---------------------------------------------------------------------------

build_rpm() {
    command -v rpmbuild >/dev/null 2>&1 ||
        die "缺少 rpmbuild（Ubuntu: sudo apt-get install -y rpm）"

    local out_rpm="${OUTPUT_DIR}/lgdm-${PKG_VERSION}-${RPM_ARCH}${WORLD_TAG:+-${WORLD_TAG}}.rpm"
    local rpmbuild_top="${WORK_DIR}/rpmbuild"
    rm -rf "$rpmbuild_top"
    mkdir -p "$rpmbuild_top"/{BUILD,RPMS,SOURCES,SPECS,SRPMS}
    local rpm_spec="${WORK_DIR}/lgdm.spec"
    cat > "$rpm_spec" <<EOF
%global debug_package %{nil}
%define __os_install_post %{nil}

Name: lgdm
Version: ${RPM_VERSION}
Release: ${RPM_RELEASE}
Summary: ${PKG_DESC_SHORT}
License: MPL-2.0
URL: ${HOMEPAGE}
AutoReqProv: no

%description
${PKG_DESC_LONG}

%install
rm -rf %{buildroot}
mkdir -p %{buildroot}
cp -a ${STAGE}/. %{buildroot}/

%post
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor >/dev/null 2>&1 || true
fi

%postun
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor >/dev/null 2>&1 || true
fi

%files
/usr/bin/lgdm
/usr/bin/lgdm-ui
/usr/bin/lgdm-engine
/usr/bin/lgdm-tui
/usr/share/applications/org.langbiantianya.LGDM.desktop
/usr/share/metainfo/org.langbiantianya.LGDM.metainfo.xml
/usr/share/icons/hicolor/22x22/apps/org.langbiantianya.LGDM.png
/usr/share/icons/hicolor/32x32/apps/org.langbiantianya.LGDM.png
/usr/share/icons/hicolor/64x64/apps/org.langbiantianya.LGDM.png
%dir /usr/share/doc/lgdm
/usr/share/doc/lgdm/LICENSE
/usr/share/doc/lgdm/README.md

%changelog
* ${CHANGELOG_DATE} langbiantianya <langbiantianya@outlook.com> - ${RPM_VERSION}-${RPM_RELEASE}
- Build for ${TARGET_LABEL}
EOF

    log_step "rpmbuild → ${RPM_ARCH}"
    local rpm_log="${WORK_DIR}/rpmbuild.log"
    if ! rpmbuild -bb --nodeps --target "$RPM_ARCH" \
        --define "_topdir ${rpmbuild_top}" \
        "$rpm_spec" >"$rpm_log" 2>&1; then
        cat "$rpm_log" >&2
        die "rpmbuild 构建失败"
    fi

    local rpm_built
    rpm_built="$(find "$rpmbuild_top/RPMS" -type f \
        -name "lgdm-${RPM_VERSION}-${RPM_RELEASE}.*.rpm" | head -n 1)"
    [[ -n "$rpm_built" ]] || die "rpmbuild 未生成 rpm 文件"
    rm -f "$out_rpm"
    cp -f "$rpm_built" "$out_rpm"
    OUTPUTS+=("$out_rpm")
    log_ok "rpm 安装包: $out_rpm ($(du -h "$out_rpm" | cut -f1))"
}

# ---------------------------------------------------------------------------
# Arch Linux (.pkg.tar.zst)
# ---------------------------------------------------------------------------

build_arch_pkg() {
    require_cmd zstd "Arch 包需要 zstd"
    require_cmd python3 "生成 .MTREE 需要 python3"
    [[ -f "${SCRIPT_DIR}/gen_arch_mtree.py" ]] || die "找不到 ${SCRIPT_DIR}/gen_arch_mtree.py"

    local arch_root="${WORK_DIR}/arch"
    rm -rf "$arch_root"
    cp -a "$STAGE" "$arch_root"

    local installed_bytes
    installed_bytes="$(find "$STAGE" -type f -printf '%s\n' | awk '{s+=$1} END {print s+0}')"

    cat > "$arch_root/.PKGINFO" <<EOF
# Generated by lgo_download_manager scripts/package_linux.sh
pkgname = lgdm
pkgbase = lgdm
xdata = pkgtype=pkg
pkgver = ${ARCH_PKGVER}-1
pkgdesc = ${PKG_DESC_SHORT}
url = ${HOMEPAGE}
builddate = ${BUILD_DATE_EPOCH}
packager = ${MAINTAINER}
size = ${installed_bytes}
arch = ${ARCH_PKG_ARCH}
license = MPL-2.0
depend = glibc
EOF

    cat > "$arch_root/.INSTALL" <<'EOF'
post_install() {
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database -q /usr/share/applications || true
  fi
  if command -v gtk-update-icon-cache >/dev/null 2>&1; then
    gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor || true
  fi
}
post_upgrade() { post_install; }
post_remove() { post_install; }
EOF
    chmod 0644 "$arch_root/.PKGINFO" "$arch_root/.INSTALL"

    find "$arch_root" -exec touch -h -d "@${BUILD_DATE_EPOCH}" {} +
    python3 "${SCRIPT_DIR}/gen_arch_mtree.py" "$arch_root" > "$arch_root/.MTREE"

    local out_pkg="${OUTPUT_DIR}/lgdm-${ARCH_PKGVER}-1-${ARCH_PKG_ARCH}.pkg.tar.zst"
    rm -f "$out_pkg"
    tar --zstd -cf "$out_pkg" \
        --sort=name --owner=0 --group=0 --numeric-owner \
        --mtime="@${BUILD_DATE_EPOCH}" \
        -C "$arch_root" .INSTALL .MTREE .PKGINFO usr

    local entries
    entries="$(tar --zstd -tf "$out_pkg")"
    grep -qx '.PKGINFO' <<<"$entries" || die "Arch 包缺少 .PKGINFO"
    grep -qx '.MTREE' <<<"$entries" || die "Arch 包缺少 .MTREE"
    grep -qx 'usr/bin/lgdm' <<<"$entries" || die "Arch 包缺少 usr/bin/lgdm"
    OUTPUTS+=("$out_pkg")
    log_ok "Arch 安装包: $out_pkg ($(du -h "$out_pkg" | cut -f1))"
}

# ---------------------------------------------------------------------------
# 执行打包
# ---------------------------------------------------------------------------

if $HAS_DEB_FORMAT; then
    build_deb
fi
if $HAS_RPM_FORMAT; then
    build_rpm
fi
if $HAS_ARCH_FORMAT; then
    build_arch_pkg
fi

echo
echo "本次产物（${TARGET_LABEL}）:"
for out in "${OUTPUTS[@]}"; do
    echo "  ${out}"
done
