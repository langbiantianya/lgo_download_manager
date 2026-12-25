#!/bin/bash
#
# scripts/package_loong64.sh
#
# 龙芯 LoongArch 打包入口，实际逻辑在 scripts/package_linux.sh。
# 用法与以前一致：
#   ./scripts/package_loong64.sh --world old    # 旧世界 ABI 1.0：deb + rpm
#   ./scripts/package_loong64.sh --world new    # 新世界 ABI 2.0：deb + rpm + Arch
#
# 详细选项见 ./scripts/package_linux.sh --help。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "${SCRIPT_DIR}/package_linux.sh" --arch loong64 "$@"
