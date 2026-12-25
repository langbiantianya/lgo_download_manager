#!/bin/bash
#
# scripts/build_flatpak.sh
#
# 构建 lgo_download_manager (LGDM) 的 Flatpak 安装包,一次可出多个架构。
#
# 用法:
#   ./scripts/build_flatpak.sh                        # 默认 x86_64 + aarch64
#   ./scripts/build_flatpak.sh --arch=x86_64          # 只出本机架构
#   ./scripts/build_flatpak.sh --arch=amd64,arm64     # 别名同样接受
#   ./scripts/build_flatpak.sh --skip-build           # 复用已有业务/UI/引擎二进制
#   ./scripts/build_flatpak.sh --install              # 出包后把本机架构那份装进用户安装
#   ./scripts/build_flatpak.sh --version=v1.0.0
#
# 产物:
#   dist/lgdm-<版本>-<架构>.flatpak        安装包(flatpak install <文件>)
#   bin/lgo_download_manager-<架构>        托盘主进程
#   bin/lgdm-ui-<架构>                     独立 UI 进程
#   bin/lgdm-engine-<架构>                 独立下载引擎进程
#   bin/lgdm-tui-<架构>                    独立终端界面（TUI）
#   dist/flatpak/<架构>/{build-dir,repo,state}/   flatpak-builder 的构建目录/仓库/缓存
#
# 依赖:
#   flatpak、flatpak-builder,以及每个目标架构的 runtime 与 SDK:
#     flatpak install --user --arch=<架构> flathub org.gnome.Sdk//51 org.gnome.Platform//51
#   (版本号取自 manifest,换 runtime 时这条命令跟着换)
#   Go 工具链(仅构建二进制时需要;--skip-build 不需要)
#   跨架构出包(例如在 x86_64 上出 aarch64)还需要 qemu-user-static,
#   让本机执行目标架构沙箱里的构建步骤;二进制本身以 CGO_ENABLED=0 纯 Go 构建,
#   不需要 C/C++ 交叉编译器。
#
# 客户端自启:沙箱内的 /app/bin/lgo_download_manager 在宿主上不存在,
# 因此托盘主进程通过 mygo App.SetOpenAtLogin 生成条目后会把 Exec 改写为
# "flatpak run <app-id> --mygo-opened-at-login",配合 manifest 的
# --filesystem=xdg-config/autostart 落在宿主 ~/.config/autostart。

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

# 默认出本机架构 + aarch64:arm64 是 Linux 桌面上除 x86_64 外最要紧的目标
# (树莓派/ARM 笔记本/Apple Silicon 上的 Linux 虚拟机)。
DEFAULT_ARCHES="x86_64,aarch64"

ARCH_LIST=""
SKIP_BUILD=false
DO_INSTALL=false
VERSION_OVERRIDE=""

# 颜色输出(与 scripts/setup_test_env.sh 保持一致)
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_ok()   { echo -e "${GREEN}[OK]${NC} $1"; }
log_step() { echo -e "${YELLOW}[..]${NC} $1"; }
log_warn() { echo -e "${YELLOW}[!!]${NC} $1"; }
die()      { echo -e "${RED}[FAIL]${NC} $1" >&2; exit 1; }

usage() {
    sed -n '3,32p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)      usage; exit 0 ;;
        --arch)         ARCH_LIST="${2:-}"; shift 2 ;;
        --arch=*)       ARCH_LIST="${1#*=}"; shift ;;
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
# 二进制误判成 x86_64,正好漏掉这个检查要拦的场景;没有 readelf 时退回 file,
# 并且只看前两个逗号分段(机器类型所在处,不含解释器)。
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

# can_run_arch <arch>:本机能否执行该架构的 ELF(原生,或经 binfmt 注册的 qemu)。
#
# 不能用 `flatpak --supported-arches`:那是**静态**列表(本机架构 + 兼容架构,
# 如 x86_64 上的 i386),装了 qemu-user-static 也不会变;真正决定"能不能在沙箱里
# 跑目标架构的 sh/install/appstream"的是 binfmt_misc 里有没有注册 qemu 解释器。
can_run_arch() {
    local arch="$1" f
    [[ "$arch" == "$HOST_ARCH" ]] && return 0
    f="/proc/sys/fs/binfmt_misc/qemu-${arch}"
    [[ -f "$f" ]] || return 1
    grep -q '^enabled' "$f" 2>/dev/null || return 1
    return 0
}

# ---------------------------------------------------------------------------
# 预检:先把所有目标架构的可行性查清,再开始动手
# ---------------------------------------------------------------------------

require_cmd flatpak
require_cmd flatpak-builder
require_cmd file

[[ -f "$MANIFEST" ]] || die "找不到 manifest: $MANIFEST"

HOST_ARCH="$(flatpak --default-arch)"
SDK_NAME="$(manifest_value sdk)"
SDK_BRANCH="$(manifest_value runtime-version)"
RUNTIME_NAME="$(manifest_value runtime)"
[[ -n "$SDK_NAME" && -n "$SDK_BRANCH" && -n "$RUNTIME_NAME" ]] ||
    die "无法从 $MANIFEST 读出 runtime / sdk / runtime-version"

IFS=',' read -r -a RAW_ARCHES <<< "${ARCH_LIST:-$DEFAULT_ARCHES}"
ARCHES=()
for a in "${RAW_ARCHES[@]}"; do
    a="$(echo "$a" | tr -d '[:space:]')"
    [[ -z "$a" ]] && continue
    [[ "$a" == "all" ]] && a="$DEFAULT_ARCHES"
    for one in ${a//,/ }; do
        ARCHES+=("$(canonical_arch "$one")")
    done
done
[[ ${#ARCHES[@]} -gt 0 ]] || die "没有要构建的架构"

# 去重并保持顺序:--arch=all,x86_64 这类写法不应该把同一个架构构建两遍。
declare -A seen_arch=()
UNIQ_ARCHES=()
for a in "${ARCHES[@]}"; do
    [[ -n "${seen_arch[$a]:-}" ]] && continue
    seen_arch[$a]=1
    UNIQ_ARCHES+=("$a")
done
ARCHES=("${UNIQ_ARCHES[@]}")

VERSION="$(build_version)"

for arch in "${ARCHES[@]}"; do
    # 1. 本机能不能执行该架构的构建步骤(沙箱里的 sh/install/appstream 等)。
    if ! can_run_arch "$arch"; then
        die "本机无法执行 ${arch} 的构建步骤,无法在该架构的沙箱里构建。
      判据: /proc/sys/fs/binfmt_misc/qemu-${arch} 是否存在且 enabled
      在 ${HOST_ARCH} 上出 ${arch} 包需要能模拟该架构(Fedora):
          sudo dnf install -y qemu-user-static
      (flatpak --supported-arches 是静态列表,只列本机架构与兼容架构,别拿它判断。)
      (本就运行在 ${arch} 上的机器不需要这一步。)"
    fi

    # 2. 该架构的 SDK 与运行时(构建/导出都要用)。
    for ref in "runtime/${SDK_NAME}/${arch}/${SDK_BRANCH}" "runtime/${RUNTIME_NAME}/${arch}/${SDK_BRANCH}"; do
        flatpak info "$ref" >/dev/null 2>&1 || die "缺少 ${arch} 的构建依赖 ${ref}
      flatpak install --user --arch=${arch} flathub ${SDK_NAME}//${SDK_BRANCH} ${RUNTIME_NAME}//${SDK_BRANCH}
      若报「未发现用于 flathub 的远程引用」:发行版自带的 flathub 可能是**过滤过**的
      (Fedora 就是),只提供本机架构的 ref;加一个用户级未过滤远端再用它装:
        flatpak remote-add --user --if-not-exists flathub-all https://dl.flathub.org/repo/flathub.flatpakrepo
        flatpak install --user --arch=${arch} flathub-all ${SDK_NAME}//${SDK_BRANCH} ${RUNTIME_NAME}//${SDK_BRANCH}"
    done
done

if $DO_INSTALL; then
    case " ${ARCHES[*]} " in
        *" ${HOST_ARCH} "*) ;;
        *) log_warn "--install 只装本机架构(${HOST_ARCH}),本次没构建它,跳过安装" ;;
    esac
fi

log_step "本机架构 ${HOST_ARCH};构建 ${ARCHES[*]};版本 ${VERSION}"

# ---------------------------------------------------------------------------
# 逐架构:编二进制 → flatpak-builder → build-bundle
# ---------------------------------------------------------------------------

for arch in "${ARCHES[@]}"; do
    echo
    log_step "===== ${arch} ====="
    BIN_PATH="${REPO_ROOT}/bin/${BIN_NAME}-${arch}"
    UI_BIN_PATH="${REPO_ROOT}/bin/${UI_BIN_NAME}-${arch}"
    ENGINE_BIN_PATH="${REPO_ROOT}/bin/${ENGINE_BIN_NAME}-${arch}"
    TUI_BIN_PATH="${REPO_ROOT}/bin/${TUI_BIN_NAME}-${arch}"
    BUILD_ROOT="${DIST_DIR}/flatpak/${arch}"
    OUT_PATH="${DIST_DIR}/lgdm-${VERSION}-${arch}.flatpak"

    if $SKIP_BUILD; then
        for path in "$BIN_PATH" "$UI_BIN_PATH" "$ENGINE_BIN_PATH" "$TUI_BIN_PATH"; do
            [[ -f "$path" ]] || die "--skip-build 指定为跳过编译,但 $path 不存在"
        done
        log_ok "复用已有二进制 $BIN_PATH、$UI_BIN_PATH、$ENGINE_BIN_PATH、$TUI_BIN_PATH"
    else
        require_cmd go "Flatpak 包里的二进制要在宿主机上编好(沙箱内未必能访问 module proxy)"

        COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
        DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
        LDFLAGS="-s -w"
        LDFLAGS+=" -X lgo_download_manager/internal/version.Version=${VERSION}"
        LDFLAGS+=" -X lgo_download_manager/internal/version.Commit=${COMMIT}"
        LDFLAGS+=" -X lgo_download_manager/internal/version.Date=${DATE}"
        UI_LDFLAGS="$LDFLAGS"

        log_step "go build → bin/${BIN_NAME}-${arch}, bin/${UI_BIN_NAME}-${arch}, bin/${ENGINE_BIN_NAME}-${arch}, bin/${TUI_BIN_NAME}-${arch}(CGO_ENABLED=0, 纯 Go)"
        mkdir -p "${REPO_ROOT}/bin"
        # 纯 Go 构建(CGO_ENABLED=0):不依赖 C/C++ 工具链或 SDK sysroot,
        # 跨架构只靠 GOARCH。
        (
            cd "$REPO_ROOT"
            export GOOS=linux GOARCH="$(goarch_of "$arch")" CGO_ENABLED=0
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
        elif [[ "$actual" != "$arch" ]]; then
            die "$path 的架构是 ${actual},与目标 ${arch} 不符;
      重新编译或删掉 bin/ 下不匹配的旧文件"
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
    log_step "flatpak-builder --arch=${arch} → ${BUILD_ROOT}"
    (
        cd "$REPO_ROOT"
        flatpak-builder \
            --force-clean \
            --arch="$arch" \
            --repo="${BUILD_ROOT}/repo" \
            --state-dir="${BUILD_ROOT}/state" \
            "${BUILD_ROOT}/build-dir" \
            "$MANIFEST"
    )

    log_step "flatpak build-bundle → $OUT_PATH"
    flatpak build-bundle \
        --arch="$arch" \
        "${BUILD_ROOT}/repo" \
        "$OUT_PATH" \
        "$APP_ID" \
        "$BRANCH"
    log_ok "${arch} 安装包 $OUT_PATH ($(du -h "$OUT_PATH" | cut -f1))"
done

# ---------------------------------------------------------------------------
# 可选安装(只装本机架构:同一个应用 ID 只能装一个架构)
# ---------------------------------------------------------------------------

if $DO_INSTALL; then
    case " ${ARCHES[*]} " in
        *" ${HOST_ARCH} "*) ;;
        *) exit 0 ;;
    esac
    host_bundle="${DIST_DIR}/lgdm-${VERSION}-${HOST_ARCH}.flatpak"
    log_step "flatpak install --user $host_bundle"
    flatpak install --user --noninteractive --assumeyes "$host_bundle"
    log_ok "已安装到用户安装(${APP_ID}//${BRANCH},${HOST_ARCH})"
fi

echo
echo "本次产物:"
for arch in "${ARCHES[@]}"; do
    echo "  ${DIST_DIR}/lgdm-${VERSION}-${arch}.flatpak"
done
echo
echo "安装(x86_64 那份为例): flatpak install --user dist/lgdm-${VERSION}-x86_64.flatpak"
echo "运行:                      flatpak run ${APP_ID}"
echo "卸载:                      flatpak uninstall --user ${APP_ID}"
