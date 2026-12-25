<#
.SYNOPSIS
    lgo_download_manager (lgdm) 的**原生架构**打包脚本:在当前机器自己的架构上
    编译并出 Windows 安装包(MSI / EXE),不做任何交叉编译。

.DESCRIPTION
    与 scripts\package.ps1 的区别 —— 后者按需交叉编译(x64 上出 arm64 包),
    本脚本只出**当前 CPU 架构**的包,并要求 -Arch 与宿主架构一致:

        pwsh -File scripts\package_native.ps1 -Arch arm64    # 只能在 arm64 Windows 上跑

    为什么单独一份给 CI 用:
      - GitHub Actions 的 windows-latest 是原生 amd64、windows-11-arm 是原生
        arm64。项目是纯 Go(UI 用 mygo,BT 的 uTP 走 anacrolix/torrent 的纯 Go
        实现),编译按 CGO_ENABLED=0 进行,不需要任何 C/C++ 工具链,原生构建
        也没有交叉工具链可挑错。
      - 交叉编译的失败模式(PE 架构与载荷不一致)在这里从根上不存在,脚本
        因此更短、更少分支。
      - 架构仍然显式传入并在运行时校验:runner 被贴错标签(或本地想在 x64 上
        执行 -Arch arm64)会立刻报错,而不是安静地出一个跑不起来的包。

    依赖(缺失时自动获取,-SkipToolInstall 可关闭):
      - MSI: WiX Toolset CLI 6.x —— 用官方 .NET 工具包(`dotnet tool install
        --global wix --version 6.0.2`)。v7 起二进制发布物要求在遵守 OSMF EULA
        的前提下使用,本项目不引入。
      - EXE: Inno Setup 6 —— CI 的 windows-latest / windows-11-arm 镜像都预装了,
        开发机上缺了才用 winget 装。
      获取 WiX **不依赖 winget**:CI 的 windows-11-arm 镜像没有 winget,而且
      winget 清单里的版本号与上游发布标签并不总是一致。

.PARAMETER Arch
    目标架构,必须与当前宿主架构一致:x64 / arm64(也接受 amd64 / aarch64)。
    CI 里显式传,用来把「runner 架构」这件事钉死。

.PARAMETER Format
    打包格式:msi / exe / both(默认 both)。

.PARAMETER Version
    覆盖版本号(默认 `git describe --tags --always --dirty`)。

.PARAMETER WinVersion
    覆盖 MSI ProductVersion / VersionInfoVersion 用的 X.Y.Z.W 数字版本。

.PARAMETER OutputDir
    安装包输出目录,默认 <repo>\dist。

.PARAMETER SkipBuild
    跳过 go build,直接使用已有的 bin\lgdm-<arch>.exe(仍校验 PE 架构)。

.PARAMETER SkipToolInstall
    工具缺失时直接报错,不尝试自动获取(下载 / winget)。

.PARAMETER WixPath
    显式指定 wix.exe。

.PARAMETER IsccPath
    显式指定 ISCC.exe。

.EXAMPLE
    pwsh -File scripts\package_native.ps1 -Arch x64

.EXAMPLE
    pwsh -File scripts\package_native.ps1 -Arch arm64 -Format msi -Version v1.0.0

.EXAMPLE
#>
#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$Arch,

    [ValidateSet('msi', 'exe', 'both')]
    [string]$Format = 'both',

    [string]$Version,
    [string]$WinVersion,
    [string]$OutputDir,
    [switch]$SkipBuild,
    [switch]$SkipToolInstall,
    [string]$WixPath,
    [string]$IsccPath
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$RepoRoot = Split-Path -Parent $PSScriptRoot
if (-not $OutputDir) { $OutputDir = Join-Path $RepoRoot 'dist' }

$BinDir = Join-Path $RepoRoot 'bin'
$IconPath = Join-Path $RepoRoot 'assets\lgdm.ico'
$WxsPath = Join-Path $RepoRoot 'installer\lgdm.wxs'
$IssPath = Join-Path $RepoRoot 'installer\installer.iss'
# dotnet tool --global 的安装目录(WiX CLI 装在这里)。
$DotnetToolsDir = Join-Path $env:USERPROFILE '.dotnet\tools'

# 不带 OSMF EULA 的最后一个 WiX 大版本;v7 起二进制发布物要求在遵守 OSMF EULA
# 的前提下使用(见 wixtoolset/wix v7.0.0 release notes),本项目不引入该依赖。
$MaxFreeWixMajor = 6

# 工具获取**不依赖 winget**:CI 的 windows-11-arm 镜像根本没带 winget
# (实测 Get-Command winget.exe 找不到),而且 winget 清单里的版本号与上游发布
# 标签不总是一致(WiX 在清单里是四段 6.0.2.0,发布标签是三段 v6.0.2)。
#
# WiX CLI 走官方 .NET 工具包(NuGet 上的 wix):版本号与发布标签一致,包本身
# RID 无关(tools/net6.0/any/),arm64 上原样能跑,dotnet 在 CI 两个 Windows
# 镜像里都有(.NET SDK 6-10)。
# 不用它的 MSI:那个只有 x64,而且 msiexec /a 在 CI 上直接以 1603 失败(实测)。
$WixToolVersion = '6.0.2'

# Inno Setup 只在开发机上需要装(CI 的两个 Windows 镜像都预装了 6.7.1)。
$InnoWingetId = 'JRSoftware.InnoSetup'

$PeMachineX64 = 0x8664
$PeMachineArm64 = 0xAA64

function Write-Step([string]$Message) {
    Write-Host ''
    Write-Host "==> $Message" -ForegroundColor Cyan
}

function Write-Note([string]$Message) {
    Write-Host "    $Message" -ForegroundColor DarkGray
}

function Invoke-Native([string]$FilePath, [string[]]$Arguments, [string]$WorkingDirectory) {
    Write-Note (("{0} {1}" -f $FilePath, ($Arguments -join ' ')).Trim())
    $cwd = (Get-Location).Path
    try {
        if ($WorkingDirectory) { Set-Location -LiteralPath $WorkingDirectory }
        # | Out-Host:否则子进程 stdout 会混进调用方的返回值里。
        & $FilePath @Arguments | Out-Host
        $code = $LASTEXITCODE
    } finally {
        Set-Location -LiteralPath $cwd
    }
    if ($code -ne 0) {
        throw ("{0} 退出码为 {1}" -f (Split-Path -Leaf $FilePath), $code)
    }
}

# ---------------------------------------------------------------------------
# 架构:只认宿主架构
# ---------------------------------------------------------------------------

# 宿主 CPU 架构。用 RuntimeInformation 而不是 $env:PROCESSOR_ARCHITECTURE:
# 后者在 ARM64 上以 x64 模拟态运行 PowerShell 时会报 AMD64,正好把「是不是
# 原生 arm64」这个判断搞反。
function Get-HostSlug {
    $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture
    switch ("$osArch") {
        'X64'   { return 'x64' }
        'Arm64' { return 'arm64' }
        default { throw "不支持的宿主架构: $osArch(本脚本只支持 x64 / arm64)" }
    }
}

function ConvertTo-Slug([string]$Value) {
    switch ($Value.Trim().ToLowerInvariant()) {
        'x64'     { return 'x64' }
        'amd64'   { return 'x64' }
        'arm64'   { return 'arm64' }
        'aarch64' { return 'arm64' }
        default   { throw "不支持的架构「$Value」;可用:x64、arm64(也接受 amd64/aarch64)" }
    }
}

$hostSlug = Get-HostSlug
$slug = ConvertTo-Slug $Arch
if ($slug -ne $hostSlug) {
    throw @"
-Arch $slug 与当前宿主架构 $hostSlug 不符:本脚本是原生构建脚本,不做交叉编译。
      在 $hostSlug 机器上请用 -Arch $hostSlug,或到 $slug 机器 / runner 上执行。
      (要交叉出包请用 scripts\package.ps1。)
"@
}

if ($slug -eq 'arm64') {
    $goarch = 'arm64'
    $wixArch = 'arm64'
    $peMachine = $PeMachineArm64
    $exePath = Join-Path $BinDir 'lgdm-arm64.exe'
    $uiExePath = Join-Path $BinDir 'lgdm-ui-arm64.exe'
    $engineExePath = Join-Path $BinDir 'lgdm-engine-arm64.exe'
    $tuiExePath = Join-Path $BinDir 'lgdm-tui-arm64.exe'
} else {
    $goarch = 'amd64'
    $wixArch = 'x64'
    $peMachine = $PeMachineX64
    $exePath = Join-Path $BinDir 'lgdm-x64.exe'
    $uiExePath = Join-Path $BinDir 'lgdm-ui-x64.exe'
    $engineExePath = Join-Path $BinDir 'lgdm-engine-x64.exe'
    $tuiExePath = Join-Path $BinDir 'lgdm-tui-x64.exe'
}

# 读 PE 头的 Machine 字段。防的是「-SkipBuild 复用了另一个架构的 bin 文件」——
# 那种情况会打出架构与载荷不匹配的安装包,装上去直接跑不起来。
function Get-PEMachine([string]$Path) {
    $fs = [System.IO.File]::OpenRead($Path)
    try {
        $br = New-Object System.IO.BinaryReader($fs)
        $fs.Position = 0x3C
        $peOffset = $br.ReadInt32()
        $fs.Position = $peOffset
        if ($br.ReadUInt32() -ne 0x4550) { return 0 }   # "PE\0\0"
        return [int]$br.ReadUInt16()
    } finally {
        $fs.Dispose()
    }
}

function Assert-PEMachine {
    foreach ($path in @($exePath, $uiExePath, $engineExePath, $tuiExePath)) {
        $machine = Get-PEMachine $path
        if ($machine -eq $peMachine) { continue }
        throw ("{0} 的 PE 架构是 0x{1:X4},期望 0x{2:X4}({3});请去掉 -SkipBuild 重新编译。" -f `
            $path, $machine, $peMachine, $slug)
    }
}

# ---------------------------------------------------------------------------
# 工具获取(WiX 走 dotnet tool,Inno Setup 走 winget)
# ---------------------------------------------------------------------------

# 取 WiX CLI,返回 wix.exe 的路径,失败返回 $null。
#
# 用官方 .NET 工具包装:`dotnet tool install --global wix --version <v>`,
# 装出来的壳在 %USERPROFILE%\.dotnet\tools\wix.exe。
# 选它而不是官方 MSI 的原因见文件头的注释(MSI 只有 x64,且 msiexec /a
# 在 CI 上以 1603 失败)。
function Install-WixCli {
    $exe = Join-Path $DotnetToolsDir 'wix.exe'
    if (Test-Path -LiteralPath $exe) { return $exe }

    if ($SkipToolInstall) { throw "缺少 WiX CLI,且指定了 -SkipToolInstall。" }

    $dotnet = Get-Command 'dotnet.exe' -ErrorAction SilentlyContinue
    if (-not $dotnet) {
        throw @"
找不到 wix.exe,也没有 dotnet,装不了 WiX CLI($WixToolVersion)。
请装 .NET SDK,或用 -WixPath 指向已有的 wix.exe:

    https://dotnet.microsoft.com/download
"@
    }

    Write-Note ("dotnet tool install --global wix --version {0}" -f $WixToolVersion)
    & $dotnet.Source @('tool', 'install', '--global', 'wix', '--version', $WixToolVersion) | Out-Host
    if ($LASTEXITCODE -ne 0) {
        # 已经装过同版本时 dotnet 会返回非 0("already installed"),不代表不可用。
        Write-Warning ("dotnet tool install 返回 {0};继续查找已安装的 wix.exe。" -f $LASTEXITCODE)
    }

    if (-not (Test-Path -LiteralPath $exe)) { return $null }
    return $exe
}

# 只在 Inno Setup 上用到 winget:CI 的两个 Windows 镜像都预装了它(6.7.1),
# Find-Iscc 直接命中,这条路径只在开发机上跑到。
function Install-WingetPackage([string]$Id, [string]$RequiredVersion, [string]$Architecture) {
    if ($SkipToolInstall) {
        throw "缺少 $Id,且指定了 -SkipToolInstall(不会尝试安装)。"
    }
    $wg = Get-Command 'winget.exe' -ErrorAction SilentlyContinue
    if (-not $wg) {
        throw "缺少 $Id,系统里也没有 winget(CI 的 windows-11-arm 镜像就没带 winget)。
      请手动安装,或用显式路径参数指给脚本(-IsccPath / -WixPath)。"
    }
    $wingetArgs = @('install', '--id', $Id, '--exact', '--silent',
        '--accept-package-agreements', '--accept-source-agreements')
    if ($RequiredVersion) { $wingetArgs += @('--version', $RequiredVersion) }
    if ($Architecture) { $wingetArgs += @('--architecture', $Architecture) }
    Write-Note ("winget {0}" -f ($wingetArgs -join ' '))
    & $wg.Source @wingetArgs | Out-Host
    if ($LASTEXITCODE -ne 0) {
        # 已装别的版本时 winget 返回负的错误码,不代表工具不可用:调用方随后
        # 会重新查找,找不到才报错。
        Write-Warning ("winget 安装 {0} 返回 {1};继续查找已安装的工具。" -f $Id, $LASTEXITCODE)
    }
}

# ---------------------------------------------------------------------------
# 版本
# ---------------------------------------------------------------------------

function Invoke-Git([string[]]$Arguments) {
    try {
        $out = & git @Arguments 2>$null
        if ($LASTEXITCODE -ne 0) { return $null }
        return ($out | Select-Object -First 1)
    } catch {
        return $null
    }
}

function Get-BuildVersion {
    if ($Version) { return $Version }
    $describe = Invoke-Git @('describe', '--tags', '--always', '--dirty')
    if ($describe) { return $describe }
    return '0.0.0-dev'
}

# MSI 要求严格的 X.Y.Z.W:git describe 的 "v0.1.0-3-gabc1234" 取前三段与
# 「距上个 tag 的提交数」作为第 4 段;解析不出数字时退回 0.0.0.0。
function Get-WindowsVersion([string]$BuildVersion) {
    if ($WinVersion) { return $WinVersion }
    $m = [regex]::Match($BuildVersion, '^v?(\d+)\.(\d+)\.(\d+)(?:-(\d+)-g[0-9a-fA-F]+)?')
    if (-not $m.Success) { return '0.0.0.0' }
    $major = [int]$m.Groups[1].Value
    $minor = [int]$m.Groups[2].Value
    $patch = [int]$m.Groups[3].Value
    $rev = 0
    if ($m.Groups[4].Success) { $rev = [int]$m.Groups[4].Value }
    # MSI 每段上限 65535,超了会被拒绝。
    foreach ($n in @($major, $minor, $patch, $rev)) {
        if ($n -gt 65535) { throw "版本段超出 MSI 允许的 65535: $BuildVersion" }
    }
    return ("{0}.{1}.{2}.{3}" -f $major, $minor, $patch, $rev)
}

# ---------------------------------------------------------------------------
# 编译
# ---------------------------------------------------------------------------

function Invoke-Build {
    $v = Get-BuildVersion
    $commit = Invoke-Git @('rev-parse', '--short', 'HEAD')
    if (-not $commit) { $commit = 'unknown' }
    $date = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')

    New-Item -ItemType Directory -Path $BinDir -Force | Out-Null
    # -H windowsgui 让 Windows 不再为 lgdm 弹 console 窗口(浏览器 lgom://
    # 协议/资源管理器拉起时不再闪黑窗);用户加 --debug 时内部 AttachConsole
    # 把日志挂回终端,行为不变。
    #
    # 纯 Go 构建(CGO_ENABLED=0):不链接任何 C 运行时,产物只依赖系统 DLL。
    $versionLdflags = @(
        '-X', "lgo_download_manager/internal/version.Version=$v",
        '-X', "lgo_download_manager/internal/version.Commit=$commit",
        '-X', "lgo_download_manager/internal/version.Date=$date"
    )
    $ldflags = (@('-s', '-w', '-H', 'windowsgui') + $versionLdflags) -join ' '
    # 独立 UI 的「关于」页直接读 internal/version，需注入与主程序一致的版本信息。
    $uiLdflags = $ldflags
    # TUI 是控制台程序，不能挂 -H windowsgui，否则窗口/终端不可用。
    $tuiLdflags = (@('-s', '-w') + $versionLdflags) -join ' '

    # GOARCH 显式给出并与宿主一致;纯 Go 构建,显式关掉 cgo。
    $env:GOOS = 'windows'
    $env:GOARCH = $goarch
    $env:CGO_ENABLED = '0'
    try {
        Invoke-Native 'go' @('build', '-trimpath', '-ldflags', $ldflags, '-o', $exePath, '.') $RepoRoot
        Invoke-Native 'go' @('build', '-trimpath', '-ldflags', $uiLdflags, '-o', $uiExePath, './cmd/lgdm-ui') $RepoRoot
        Invoke-Native 'go' @('build', '-trimpath', '-ldflags', $ldflags, '-o', $engineExePath, './cmd/lgdm-engine') $RepoRoot
        Invoke-Native 'go' @('build', '-trimpath', '-ldflags', $tuiLdflags, '-o', $tuiExePath, './cmd/lgdm-tui') $RepoRoot
    } finally {
        Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    }

    $size = [math]::Round((Get-Item -LiteralPath $exePath).Length / 1MB, 1)
    Write-Note ("built {0} ({1} MB, GOARCH={2}, version {3}, commit {4})" -f
        $exePath, $size, $goarch, $v, $commit)
    $uiSize = [math]::Round((Get-Item -LiteralPath $uiExePath).Length / 1MB, 1)
    Write-Note ("built {0} ({1} MB, standalone UI)" -f $uiExePath, $uiSize)
    $engineSize = [math]::Round((Get-Item -LiteralPath $engineExePath).Length / 1MB, 1)
    Write-Note ("built {0} ({1} MB, download engine)" -f $engineExePath, $engineSize)
    $tuiSize = [math]::Round((Get-Item -LiteralPath $tuiExePath).Length / 1MB, 1)
    Write-Note ("built {0} ({1} MB, standalone TUI)" -f $tuiExePath, $tuiSize)
}

# ---------------------------------------------------------------------------
# 打包工具
# ---------------------------------------------------------------------------

function Get-WixMajor([string]$WixExe) {
    try {
        $out = & $WixExe --version 2>$null
        if ($LASTEXITCODE -ne 0) { return 0 }
        $text = ($out | Select-Object -First 1)
        $m = [regex]::Match([string]$text, '^\s*(\d+)\.')
        if ($m.Success) { return [int]$m.Groups[1].Value }
    } catch {
        return 0
    }
    return 0
}

# 查找 wix.exe:显式指定 → PATH → dotnet tool 目录 → Program Files\WiX Toolset v*。
function Find-Wix {
    if ($WixPath) {
        if (-not (Test-Path -LiteralPath $WixPath)) { throw "-WixPath 指向的文件不存在: $WixPath" }
        return @{ Path = (Resolve-Path -LiteralPath $WixPath).Path; Major = 0 }
    }

    $cmd = Get-Command 'wix.exe' -ErrorAction SilentlyContinue
    if ($cmd) { return @{ Path = $cmd.Source; Major = (Get-WixMajor $cmd.Source) } }

    # 本脚本用 dotnet tool 装的 WiX CLI 就在这里。
    $toolExe = Join-Path $DotnetToolsDir 'wix.exe'
    if (Test-Path -LiteralPath $toolExe) {
        return @{ Path = $toolExe; Major = (Get-WixMajor $toolExe) }
    }

    $found = @()
    foreach ($root in @(${env:ProgramFiles}, ${env:ProgramFiles(x86)})) {
        if (-not $root -or -not (Test-Path -LiteralPath $root)) { continue }
        foreach ($dir in (Get-ChildItem -LiteralPath $root -Directory -Filter 'WiX Toolset v*' -ErrorAction SilentlyContinue)) {
            $exe = Join-Path $dir.FullName 'bin\wix.exe'
            if (Test-Path -LiteralPath $exe) {
                $found += @{ Path = $exe; Major = (Get-WixMajor $exe) }
            }
        }
    }
    if ($found.Count -eq 0) { return $null }

    # 优先不带 OSMF EULA 的 v6 及以下。
    $free = $found | Where-Object { $_.Major -gt 0 -and $_.Major -le $MaxFreeWixMajor }
    if ($free) { return ($free | Sort-Object { $_.Major } -Descending | Select-Object -First 1) }
    return ($found | Select-Object -First 1)
}

function Find-Iscc {
    if ($IsccPath) {
        if (-not (Test-Path -LiteralPath $IsccPath)) { throw "-IsccPath 指向的文件不存在: $IsccPath" }
        return (Resolve-Path -LiteralPath $IsccPath).Path
    }

    $cmd = Get-Command 'ISCC.exe' -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }

    # NB: 括号不能省 —— `@($a + '\Programs', $b)` 会被解析成「把数组拼成
    # 一个字符串」,得到一个不存在的路径。
    $localPrograms = $null
    if (${env:LOCALAPPDATA}) { $localPrograms = Join-Path ${env:LOCALAPPDATA} 'Programs' }

    $candidates = @()
    foreach ($base in @($localPrograms, ${env:ProgramFiles(x86)}, ${env:ProgramFiles})) {
        if (-not $base) { continue }
        foreach ($ver in @('7', '6')) {
            $candidates += (Join-Path $base ("Inno Setup {0}\ISCC.exe" -f $ver))
        }
    }
    foreach ($c in $candidates) {
        if (Test-Path -LiteralPath $c) { return (Resolve-Path -LiteralPath $c).Path }
    }
    return $null
}

# ---------------------------------------------------------------------------
# 出包
# ---------------------------------------------------------------------------

function New-MsiPackage([string]$BuildVersion, [string]$NumericVersion) {
    $wix = Find-Wix
    if (-not $wix) {
        Write-Step "获取 WiX Toolset CLI v$WixToolVersion"
        $wixExe = Install-WixCli
        if ($wixExe) { $wix = @{ Path = $wixExe; Major = (Get-WixMajor $wixExe) } }
    }
    if (-not $wix) {
        throw "找不到 wix.exe,也没能装上 WiX CLI v$WixToolVersion。请用 -WixPath 指定。"
    }
    if ($wix.Major -gt $MaxFreeWixMajor) {
        throw @"
wix.exe 是 v$($wix.Major)($($wix.Path)),它的二进制发布物要求在遵守 OSMF EULA 的前提下
使用,本项目不引入该依赖。请换回 v${WixToolVersion}:

    dotnet tool uninstall --global wix
    dotnet tool install --global wix --version $WixToolVersion

或用 -WixPath 指向已有的 v$MaxFreeWixMajor 及以下 wix.exe。
"@
    }

    $outMsi = Join-Path $OutputDir ("lgdm-setup-{0}-{1}.msi" -f $BuildVersion, $slug)
    # -arch 决定 <Package> 的平台,-d Arch 决定打哪个二进制,两者必须一致。
    Invoke-Native $wix.Path @(
        'build', $WxsPath,
        '-arch', $wixArch,
        '-d', ("ProductVersion={0}" -f $NumericVersion),
        '-d', ("Arch={0}" -f $slug),
        '-o', $outMsi
    ) $RepoRoot
    return $outMsi
}

function New-ExePackage([string]$BuildVersion, [string]$NumericVersion) {
    $iscc = Find-Iscc
    if (-not $iscc) {
        Write-Step "安装 Inno Setup($InnoWingetId)"
        # Inno Setup 的 winget 清单只有 x86 安装包(innosetup-<版本>.exe,机器级/用户级
        # 两条都是 x86);显式指定,免得 arm64 机器上依赖 winget 的架构回退。
        Install-WingetPackage $InnoWingetId $null 'x86'
        $iscc = Find-Iscc
    }
    if (-not $iscc) {
        throw "找不到 ISCC.exe。请安装 Inno Setup($InnoWingetId)或用 -IsccPath 指定。"
    }

    # .iss 从环境变量读版本号(ISPP 的 GetEnv),/DMyArch 选架构与载荷,
    # 输出目录用 ISCC 的 /O 覆盖 .iss 里的 OutputDir。
    $env:LDM_VERSION = $BuildVersion
    $env:LDM_WIN_VERSION = $NumericVersion
    try {
        Invoke-Native $iscc @(('/DMyArch={0}' -f $slug), ('/O{0}' -f $OutputDir), $IssPath) $RepoRoot
    } finally {
        Remove-Item Env:LDM_VERSION -ErrorAction SilentlyContinue
        Remove-Item Env:LDM_WIN_VERSION -ErrorAction SilentlyContinue
    }

    return (Join-Path $OutputDir ("lgdm-setup-{0}-{1}.exe" -f $BuildVersion, $slug))
}

# ---------------------------------------------------------------------------
# 主流程
# ---------------------------------------------------------------------------

foreach ($required in @($WxsPath, $IssPath, $IconPath)) {
    if (-not (Test-Path -LiteralPath $required)) {
        throw "缺少打包所需文件: $required"
    }
}

$buildVersion = Get-BuildVersion
$numericVersion = Get-WindowsVersion $buildVersion

Write-Step "打包 lgo_download_manager(原生 ${slug})"
Write-Note "repo        $RepoRoot"
Write-Note "host         $hostSlug"
Write-Note "arch         $slug (GOARCH=$goarch)"
Write-Note "format       $Format"
Write-Note "version      $buildVersion (MSI/VersionInfo: $numericVersion)"

New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null

if (-not $SkipBuild) {
    Write-Step "go build ($slug)"
    Invoke-Build
} else {
    foreach ($path in @($exePath, $uiExePath, $engineExePath, $tuiExePath)) {
        if (-not (Test-Path -LiteralPath $path)) {
            throw ("-SkipBuild 指定为跳过编译,但 {0} 不存在" -f $path)
        }
    }
}
Assert-PEMachine

$artifacts = @()
if ($Format -eq 'msi' -or $Format -eq 'both') {
    Write-Step "MSI(WiX, $slug)"
    $artifacts += (New-MsiPackage $buildVersion $numericVersion)
}
if ($Format -eq 'exe' -or $Format -eq 'both') {
    Write-Step "EXE(Inno Setup, $slug)"
    $artifacts += (New-ExePackage $buildVersion $numericVersion)
}

Write-Step '产物'
foreach ($a in $artifacts) {
    if (-not (Test-Path -LiteralPath $a)) { throw "打包结束但产物不存在: $a" }
    $size = [math]::Round((Get-Item -LiteralPath $a).Length / 1MB, 1)
    Write-Host ("    {0} ({1} MB)" -f $a, $size)
}
