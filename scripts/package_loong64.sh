#!/bin/bash
#
# scripts/package_loong64.sh
#
# 使用龙芯官方 Go 工具链交叉编译并直接生成 LoongArch 的 .deb / .rpm 安装包。
#
# 用法:
#   ./scripts/package_loong64.sh --world old              # 旧世界 ABI 1.0
#   ./scripts/package_loong64.sh --world new              # 新世界 ABI 2.0
#   ./scripts/package_loong64.sh --world old \
#       --toolchain-tar /path/to/go1.27.5.linux-amd64.tar.gz
#   ./scripts/package_loong64.sh --world new --version v1.2.3
#
# 产物:
#   dist/lgdm-<版本>-<deb架构>-abi<ABI>.deb
#   dist/lgdm-<版本>-<rpm架构>-abi<ABI>.rpm
#
# 工具链:
#   旧世界(ABI 1.0): go1.27.5.linux-amd64.tar.gz
#     https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi1.0/go1.27.5.linux-amd64.tar.gz
#   新世界(ABI 2.0): go1.27.1.linux-amd64.tar.gz
#     https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi2.0/go1.27.1.linux-amd64.tar.gz
#   工具链本身是 linux-amd64,在 x86_64 宿主机上以 GOOS=linux GOARCH=loong64
#   CGO_ENABLED=0 交叉编译三个二进制;下载后缓存在 .tools/loong64-go/<world>/。
#
# 注意:
#   - 新世界工具链是 Go 1.27.1,低于 go.mod / mygo 的 go 版本下限;
#     脚本会在临时副本里用宿主机 Go 生成 vendor、下调模块语言版本标注后再用
#     龙芯工具链编译,不改动工作区里的 go.mod 与依赖缓存。
#   - 旧世界 deb 架构为 loongarch64,新世界 Debian 架构为 loong64;
#     rpm 架构统一为 loongarch64。
#
# 依赖:
#   编译: curl、tar、x86_64 宿主机;ABI 2.0 还需要宿主机 Go(仅用于生成 vendor)。
#   打包: dpkg-deb(缺失时回退到 ar + tar 手工封装)、rpmbuild(Ubuntu 安装 rpm 包)。
#   校验: readelf(binutils)。

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

WORLD=""
VERSION_OVERRIDE=""
TOOLCHAIN_URL=""
TOOLCHAIN_TAR=""
TOOLCHAIN_DIR=""
OUTPUT_DIR="${REPO_ROOT}/dist"
DEB_ARCH_OVERRIDE=""
RPM_ARCH_OVERRIDE=""

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_ok()   { echo -e "${GREEN}[OK]${NC} $1"; }
log_step() { echo -e "${YELLOW}[..]${NC} $1"; }
die()      { echo -e "${RED}[FAIL]${NC} $1" >&2; exit 1; }

usage() {
    sed -n '3,35p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)            usage; exit 0 ;;
        --world)              WORLD="${2:-}"; shift 2 ;;
        --world=*)            WORLD="${1#*=}"; shift ;;
        --version)            VERSION_OVERRIDE="${2:-}"; shift 2 ;;
        --version=*)          VERSION_OVERRIDE="${1#*=}"; shift ;;
        --toolchain-url)      TOOLCHAIN_URL="${2:-}"; shift 2 ;;
        --toolchain-url=*)    TOOLCHAIN_URL="${1#*=}"; shift ;;
        --toolchain-tar)      TOOLCHAIN_TAR="${2:-}"; shift 2 ;;
        --toolchain-tar=*)    TOOLCHAIN_TAR="${1#*=}"; shift ;;
        --toolchain-dir)      TOOLCHAIN_DIR="${2:-}"; shift 2 ;;
        --toolchain-dir=*)    TOOLCHAIN_DIR="${1#*=}"; shift ;;
        --output-dir)         OUTPUT_DIR="${2:-}"; shift 2 ;;
        --output-dir=*)       OUTPUT_DIR="${1#*=}"; shift ;;
        --deb-arch)           DEB_ARCH_OVERRIDE="${2:-}"; shift 2 ;;
        --deb-arch=*)         DEB_ARCH_OVERRIDE="${1#*=}"; shift ;;
        --rpm-arch)           RPM_ARCH_OVERRIDE="${2:-}"; shift 2 ;;
        --rpm-arch=*)         RPM_ARCH_OVERRIDE="${1#*=}"; shift ;;
        *)                    die "未知参数: $1(用 --help 看用法)" ;;
    esac
done

[[ -n "$WORLD" ]] || die "必须指定 --world old 或 --world new(用 --help 看用法)"

case "$WORLD" in
    old)
        ABI="1.0"
        WORLD_LABEL="old world ABI 1.0"
        WORLD_TAG="abi1.0"
        DEFAULT_URL="https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi1.0/go1.27.5.linux-amd64.tar.gz"
        DEB_ARCH="${DEB_ARCH_OVERRIDE:-loongarch64}"
        RPM_ARCH="${RPM_ARCH_OVERRIDE:-loongarch64}"
        EXPECT_ABI_FLAG="OBJ-v0"
        ;;
    new)
        ABI="2.0"
        WORLD_LABEL="new world ABI 2.0"
        WORLD_TAG="abi2.0"
        DEFAULT_URL="https://ftp.loongnix.cn/toolchain/golang/go-1.27/abi2.0/go1.27.1.linux-amd64.tar.gz"
        DEB_ARCH="${DEB_ARCH_OVERRIDE:-loong64}"
        RPM_ARCH="${RPM_ARCH_OVERRIDE:-loongarch64}"
        EXPECT_ABI_FLAG="OBJ-v1"
        ;;
    *)
        die "不支持的 --world: $WORLD(可选 old / new)"
        ;;
esac

require_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "缺少命令 $1${2:+:$2}"
}

version_lt() {
    [[ "$1" != "$2" && "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -n 1)" == "$1" ]]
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

require_cmd curl
require_cmd tar
require_cmd readelf "binutils 提供 ELF 架构与 ABI 校验"
require_cmd file

HOST_ARCH="$(uname -m)"
[[ "$HOST_ARCH" == "x86_64" ]] ||
    die "龙芯 Go 工具链是 linux-amd64 构建,需要 x86_64 宿主机(当前: ${HOST_ARCH})"

# ---------------------------------------------------------------------------
# 工具链准备
# ---------------------------------------------------------------------------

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
            log_step "下载龙芯 Go 工具链(${WORLD_LABEL}): $URL"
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

# 必须在没有 go.mod 的目录里查询,并关闭自动切换工具链,否则 Go 1.27.1 会
# 根据当前目录 go.mod 自动下载更新的官方工具链。
toolchain_goversion="$(cd /tmp && env GOROOT="$GO_ROOT" GOENV=off GOTOOLCHAIN=local "$GO_BIN" env GOVERSION)"
TOOLCHAIN_VERSION="$(printf '%s' "$toolchain_goversion" | sed -E 's/^go([0-9]+(\.[0-9]+){0,2}).*/\1/')"
[[ -n "$TOOLCHAIN_VERSION" ]] || die "无法识别工具链版本: $toolchain_goversion"
MOD_GO_VERSION="$(awk '$1 == "go" {print $2; exit}' "$REPO_ROOT/go.mod")"
[[ -n "$MOD_GO_VERSION" ]] || die "无法从 go.mod 读取 go 版本"

log_step "龙芯 ${WORLD_LABEL}:工具链 Go ${TOOLCHAIN_VERSION},go.mod 要求 Go ${MOD_GO_VERSION}"

# 新世界工具链是 Go 1.27.1,而 go.mod 要求 1.27.4、mygo 要求 1.27.3。
# 用宿主机 Go 在临时副本里生成 vendor,把依赖模块的 go 版本标注下调到工具链
# 版本(仅解除最低版本门禁,不改变语言主版本)后再用龙芯工具链编译。
NEED_VENDOR=false
if version_lt "$TOOLCHAIN_VERSION" "$MOD_GO_VERSION"; then
    NEED_VENDOR=true
fi

RAW_VERSION="${VERSION_OVERRIDE:-$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)}"
[[ -n "$RAW_VERSION" ]] || RAW_VERSION="0.0.0-dev"
PKG_VERSION="$(normalize_pkg_version "$RAW_VERSION")"
RPM_VERSION="$(printf '%s' "$PKG_VERSION" | sed 's/[+~]/./g; s/\.\{2,\}/./g; s/^\.*//; s/\.*$//')"
[[ -n "$RPM_VERSION" ]] || RPM_VERSION="0.0.0"
RPM_RELEASE="1.${WORLD_TAG}"

COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w"
LDFLAGS+=" -X lgo_download_manager/internal/version.Version=${RAW_VERSION}"
LDFLAGS+=" -X lgo_download_manager/internal/version.Commit=${COMMIT}"
LDFLAGS+=" -X lgo_download_manager/internal/version.Date=${DATE}"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/lgdm-${WORLD_TAG}-XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

BUILD_SRC="$REPO_ROOT"
MOD_FLAGS=()
if $NEED_VENDOR; then
    require_cmd go "工具链 Go ${TOOLCHAIN_VERSION} 低于 go.mod ${MOD_GO_VERSION},需要宿主机 Go 生成 vendor"
    HOST_GOVERSION="$(cd /tmp && env GOENV=off GOTOOLCHAIN=local go env GOVERSION)"
    HOST_VERSION="$(printf '%s' "$HOST_GOVERSION" | sed -E 's/^go([0-9]+(\.[0-9]+){0,2}).*/\1/')"
    if version_lt "$HOST_VERSION" "$MOD_GO_VERSION"; then
        die "宿主机 Go ${HOST_VERSION} 低于 go.mod 要求的 ${MOD_GO_VERSION},无法生成 vendor"
    fi

    BUILD_SRC="${WORK_DIR}/src"
    mkdir -p "$BUILD_SRC"
    log_step "复制源码到临时目录并生成 vendor(宿主机 Go ${HOST_VERSION})"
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
        GOENV=off GOTOOLCHAIN=local go mod vendor
    )
    sed -i "s/^go [0-9][0-9.]*$/go ${TOOLCHAIN_VERSION}/" "$BUILD_SRC/go.mod"
    sed -i "s/; go [0-9][0-9.]*/; go ${TOOLCHAIN_VERSION}/g" "$BUILD_SRC/vendor/modules.txt"
    MOD_FLAGS=(-mod=vendor)
fi

# ---------------------------------------------------------------------------
# 编译三个二进制
# ---------------------------------------------------------------------------

STAGE="$WORK_DIR/pkg"
mkdir -p "$STAGE/usr/bin" \
    "$STAGE/usr/share/applications" \
    "$STAGE/usr/share/metainfo" \
    "$STAGE/usr/share/icons/hicolor/22x22/apps" \
    "$STAGE/usr/share/icons/hicolor/32x32/apps" \
    "$STAGE/usr/share/icons/hicolor/64x64/apps" \
    "$STAGE/usr/share/doc/lgdm"

log_step "交叉编译 GOOS=linux GOARCH=loong64(CGO_ENABLED=0,${WORLD_LABEL})"
build_go() {
    local out="$1" pkg="$2"
    (
        cd "$BUILD_SRC"
        env GOROOT="$GO_ROOT" GOENV=off GOTOOLCHAIN=local \
            GOOS=linux GOARCH=loong64 CGO_ENABLED=0 \
            "$GO_BIN" build "${MOD_FLAGS[@]}" -buildvcs=false -trimpath -ldflags "$LDFLAGS" -o "$out" "$pkg"
    )
}
build_go "$STAGE/usr/bin/lgdm" .
build_go "$STAGE/usr/bin/lgdm-ui" ./cmd/lgdm-ui
build_go "$STAGE/usr/bin/lgdm-engine" ./cmd/lgdm-engine

for bin in lgdm lgdm-ui lgdm-engine; do
    path="$STAGE/usr/bin/$bin"
    header="$(LC_ALL=C readelf -h "$path")"
    grep -q 'LoongArch' <<<"$header" || die "$bin 不是 LoongArch ELF"
    grep -q -- "$EXPECT_ABI_FLAG" <<<"$header" ||
        die "$bin 的 ABI 标志不是 ${EXPECT_ABI_FLAG}: $(grep 'Flags:' <<<"$header")"
done
log_ok "三个二进制均为 LoongArch ELF 且 ABI 标志为 ${EXPECT_ABI_FLAG}"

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

MAINTAINER_SCRIPT='#!/bin/sh
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor >/dev/null 2>&1 || true
fi
exit 0
'

# ---------------------------------------------------------------------------
# .deb (apt)
# ---------------------------------------------------------------------------

mkdir -p "$OUTPUT_DIR"
OUT_DEB="${OUTPUT_DIR}/lgdm-${PKG_VERSION}-${DEB_ARCH}-${WORLD_TAG}.deb"
DEB_DIR="${WORK_DIR}/deb"
cp -a "$STAGE" "$DEB_DIR"
mkdir -p "$DEB_DIR/DEBIAN"
INSTALLED_SIZE="$(du -sk "$STAGE" | awk '{print $1}')"
cat > "$DEB_DIR/DEBIAN/control" <<EOF
Package: lgdm
Version: ${PKG_VERSION}
Architecture: ${DEB_ARCH}
Maintainer: langbiantianya <langbiantianya@outlook.com>
Installed-Size: ${INSTALLED_SIZE}
Section: net
Priority: optional
Homepage: https://github.com/langbiantianya/lgo_download_manager
Description: LGo Download Manager (LoongArch ${WORLD_LABEL})
 Multi-protocol download manager (HTTP/HTTPS/FTP/WebDAV/BitTorrent) with a
 native desktop UI. This package targets the LoongArch ${WORLD_LABEL}.
EOF
printf '%s' "$MAINTAINER_SCRIPT" > "$DEB_DIR/DEBIAN/postinst"
printf '%s' "$MAINTAINER_SCRIPT" > "$DEB_DIR/DEBIAN/postrm"
chmod 0644 "$DEB_DIR/DEBIAN/control"
chmod 0755 "$DEB_DIR/DEBIAN/postinst" "$DEB_DIR/DEBIAN/postrm"

rm -f "$OUT_DEB"
if command -v dpkg-deb >/dev/null 2>&1; then
    dpkg-deb --root-owner-group -Zxz --build "$DEB_DIR" "$OUT_DEB" >/dev/null
else
    require_cmd ar "缺少 dpkg-deb 时需要 ar 手工封装 deb"
    DEB_RAW="${WORK_DIR}/deb-raw"
    mkdir -p "$DEB_RAW"
    printf '2.0\n' > "$DEB_RAW/debian-binary"
    cp -a "$STAGE/." "$DEB_DIR/"
    chmod 0755 "$DEB_DIR/usr/bin/"*
    chmod 0644 "$DEB_DIR/DEBIAN/control"
    chmod 0755 "$DEB_DIR/DEBIAN/postinst" "$DEB_DIR/DEBIAN/postrm"
    (
        cd "$DEB_DIR/DEBIAN"
        tar --sort=name --owner=0 --group=0 --numeric-owner -cJf "$DEB_RAW/control.tar.xz" .
    )
    (
        cd "$DEB_DIR"
        tar --sort=name --owner=0 --group=0 --numeric-owner --exclude='./DEBIAN' -cJf "$DEB_RAW/data.tar.xz" .
    )
    (
        cd "$DEB_RAW"
        ar rcD "$OUT_DEB" debian-binary control.tar.xz data.tar.xz
    )
fi
log_ok "deb 安装包: $OUT_DEB ($(du -h "$OUT_DEB" | cut -f1))"

# ---------------------------------------------------------------------------
# .rpm
# ---------------------------------------------------------------------------

if ! command -v rpmbuild >/dev/null 2>&1; then
    die "缺少 rpmbuild(Ubuntu: sudo apt-get install -y rpm)"
fi

RPMBUILD_TOP="${WORK_DIR}/rpmbuild"
mkdir -p "$RPMBUILD_TOP"/{BUILD,RPMS,SOURCES,SPECS,SRPMS}
CHANGELOG_DATE="$(LC_ALL=C date -u '+%a %b %d %Y')"
RPM_SPEC="${WORK_DIR}/lgdm.spec"
cat > "$RPM_SPEC" <<EOF
%global debug_package %{nil}
%define __os_install_post %{nil}

Name: lgdm
Version: ${RPM_VERSION}
Release: ${RPM_RELEASE}
Summary: LGo Download Manager (LoongArch ${WORLD_LABEL})
License: MPL-2.0
URL: https://github.com/langbiantianya/lgo_download_manager
AutoReqProv: no

%description
LGo Download Manager (lgdm) is a multi-protocol download manager with a native
desktop UI. This package targets the LoongArch ${WORLD_LABEL}.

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
- Build for LoongArch ${WORLD_LABEL}
EOF

log_step "rpmbuild → ${RPM_ARCH}"
RPM_LOG="${WORK_DIR}/rpmbuild.log"
if ! rpmbuild -bb --nodeps --target "$RPM_ARCH" \
    --define "_topdir ${RPMBUILD_TOP}" \
    "$RPM_SPEC" >"$RPM_LOG" 2>&1; then
    cat "$RPM_LOG" >&2
    die "rpmbuild 构建失败"
fi

RPM_BUILT="$(find "$RPMBUILD_TOP/RPMS" -type f \
    -name "lgdm-${RPM_VERSION}-${RPM_RELEASE}.*.rpm" | head -n 1)"
[[ -n "$RPM_BUILT" ]] || die "rpmbuild 未生成 rpm 文件"
OUT_RPM="${OUTPUT_DIR}/lgdm-${PKG_VERSION}-${RPM_ARCH}-${WORLD_TAG}.rpm"
cp -f "$RPM_BUILT" "$OUT_RPM"
log_ok "rpm 安装包: $OUT_RPM ($(du -h "$OUT_RPM" | cut -f1))"

echo
echo "本次产物(${WORLD_LABEL}):"
echo "  ${OUT_DEB}"
echo "  ${OUT_RPM}"
