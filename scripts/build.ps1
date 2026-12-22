#requires -Version 7.0
<#
.SYNOPSIS
GiWiFi 本地/交叉构建脚本（PowerShell 7+，可在 Windows、Linux 与 macOS 上运行）。

.DESCRIPTION
与 scripts/build.sh 提供一致的动作、默认构建参数与输出约定；环境变量优先于默认值。
支持直接调用：
  pwsh scripts/build.ps1 build
  pwsh scripts/build.ps1 check
  pwsh scripts/build.ps1 fmt vet test
#>
[CmdletBinding(PositionalBinding = $false)]
param(
    [Alias('h')]
    [switch]$Help,

    [Parameter(Position = 0, ValueFromRemainingArguments = $true)]
    [string[]]$Actions = @()
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$RepoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
Set-Location -LiteralPath $RepoRoot

function Show-Usage {
    @'
用法：pwsh scripts/build.ps1 [动作 ...]

动作（可组合；未指定时默认执行 build）：
  build    构建 Go 二进制到 dist/
  fmt      使用 gofmt -w 格式化仓库中的 Go 源码
  vet      运行 go vet ./...
  test     运行 go test ./... -count=1
  check    只读检查：gofmt -l 无输出，再执行 vet 与 test
  clean    删除 dist/ 目录
  help     显示本帮助

环境变量（均可选，默认值如下）：
  PKG_NAME=giwifi-portal
  PKG_VERSION=1.0.0_rc1
  GO=go                  GOFMT=gofmt
  GOOS / GOARCH         默认取 go env GOOS / go env GOARCH
  GOARM / GOMIPS / GOMIPS64
  OUT=dist/<PKG_NAME>[.exe]（GOOS=windows 时追加 .exe）
  CGO_ENABLED=0  GOTOOLCHAIN=local  GOPROXY=off  GOWORK=off
  TAGS="netgo osusergo"
  LDFLAGS="-s -w -X <GO_PKG>/internal/version.Version=<PKG_VERSION>"
  GO_PKG=github.com/zhz8888/luci-app-giwifi-portal

示例：
  pwsh scripts/build.ps1 build
  pwsh scripts/build.ps1 check
  $env:GOOS='linux'; $env:GOARCH='arm64'; $env:OUT='dist/giwifi-portal-linux-arm64'; pwsh scripts/build.ps1 build
  Remove-Item Env:GOOS,Env:GOARCH,Env:OUT -ErrorAction SilentlyContinue
'@ | Write-Host
}

function Get-EnvOrDefault {
    param(
        [Parameter(Mandatory = $true)][string]$Name,
        [Parameter(Mandatory = $true)][AllowEmptyString()][string]$Default
    )
    $value = [Environment]::GetEnvironmentVariable($Name)
    if ([string]::IsNullOrEmpty($value)) { return $Default }
    return $value
}

function Assert-NativeSuccess {
    param(
        [Parameter(Mandatory = $true)][string]$Activity,
        [Parameter(Mandatory = $true)][int]$ExitCode
    )
    if ($ExitCode -ne 0) {
        throw "$Activity 失败（退出码 $ExitCode）"
    }
}

if ($Help) {
    Show-Usage
    exit 0
}

$actionList = @($Actions | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
if ($actionList.Count -eq 0) {
    $actionList = @('build')
}
if ($actionList -contains '-h' -or $actionList -contains '--help' -or $actionList -contains 'help') {
    Show-Usage
    exit 0
}
$valid = @('build', 'fmt', 'vet', 'test', 'check', 'clean')
foreach ($action in $actionList) {
    if ($valid -notcontains $action) {
        [Console]::Error.WriteLine("[ERROR] 未知动作: $action（可用: build fmt vet test check clean help）")
        exit 2
    }
}

$PkgName = Get-EnvOrDefault 'PKG_NAME' 'giwifi-portal'
$PkgVersion = Get-EnvOrDefault 'PKG_VERSION' '1.0.0_rc1'
$GoPkg = Get-EnvOrDefault 'GO_PKG' 'github.com/zhz8888/luci-app-giwifi-portal'
$Go = Get-EnvOrDefault 'GO' 'go'
$GoFmt = Get-EnvOrDefault 'GOFMT' 'gofmt'
$CgoEnabled = Get-EnvOrDefault 'CGO_ENABLED' '0'
$GoToolchain = Get-EnvOrDefault 'GOTOOLCHAIN' 'local'
$GoProxy = Get-EnvOrDefault 'GOPROXY' 'off'
$GoWork = Get-EnvOrDefault 'GOWORK' 'off'
$Tags = Get-EnvOrDefault 'TAGS' 'netgo osusergo'
$GoArm = Get-EnvOrDefault 'GOARM' ''
$GoMips = Get-EnvOrDefault 'GOMIPS' ''
$GoMips64 = Get-EnvOrDefault 'GOMIPS64' ''
$LdFlags = Get-EnvOrDefault 'LDFLAGS' ''
if ([string]::IsNullOrEmpty($LdFlags)) {
    $LdFlags = "-s -w -X $GoPkg/internal/version.Version=$PkgVersion"
}
$GoOs = Get-EnvOrDefault 'GOOS' ''
if ([string]::IsNullOrEmpty($GoOs)) {
    $goOsRaw = & $Go env GOOS
    Assert-NativeSuccess 'go env GOOS' $LASTEXITCODE
    $GoOs = ([string]($goOsRaw | Select-Object -First 1)).Trim()
}
$GoArch = Get-EnvOrDefault 'GOARCH' ''
if ([string]::IsNullOrEmpty($GoArch)) {
    $goArchRaw = & $Go env GOARCH
    Assert-NativeSuccess 'go env GOARCH' $LASTEXITCODE
    $GoArch = ([string]($goArchRaw | Select-Object -First 1)).Trim()
}
$Out = Get-EnvOrDefault 'OUT' ''
if ([string]::IsNullOrEmpty($Out)) {
    $Exe = if ($GoOs -eq 'windows') { '.exe' } else { '' }
    $Out = "dist/$PkgName$Exe"
}

function Invoke-Build {
    $outDir = Split-Path -Parent $Out
    if ($outDir) {
        New-Item -ItemType Directory -Force -Path $outDir | Out-Null
    }
    $names = @('CGO_ENABLED', 'GOOS', 'GOARCH', 'GOARM', 'GOMIPS', 'GOMIPS64', 'GOTOOLCHAIN', 'GOPROXY', 'GOWORK')
    $saved = @{}
    foreach ($name in $names) {
        $saved[$name] = [Environment]::GetEnvironmentVariable($name)
    }
    try {
        [Environment]::SetEnvironmentVariable('CGO_ENABLED', $CgoEnabled, 'Process')
        [Environment]::SetEnvironmentVariable('GOOS', $GoOs, 'Process')
        [Environment]::SetEnvironmentVariable('GOARCH', $GoArch, 'Process')
        [Environment]::SetEnvironmentVariable('GOARM', $GoArm, 'Process')
        [Environment]::SetEnvironmentVariable('GOMIPS', $GoMips, 'Process')
        [Environment]::SetEnvironmentVariable('GOMIPS64', $GoMips64, 'Process')
        [Environment]::SetEnvironmentVariable('GOTOOLCHAIN', $GoToolchain, 'Process')
        [Environment]::SetEnvironmentVariable('GOPROXY', $GoProxy, 'Process')
        [Environment]::SetEnvironmentVariable('GOWORK', $GoWork, 'Process')
        & $Go build -trimpath -buildvcs=false -tags $Tags -ldflags $LdFlags -o $Out .
        Assert-NativeSuccess 'go build' $LASTEXITCODE
    }
    finally {
        foreach ($name in $names) {
            [Environment]::SetEnvironmentVariable($name, $saved[$name], 'Process')
        }
    }
    Write-Host "built $Out ($PkgName $PkgVersion, GOOS=$GoOs GOARCH=$GoArch)"
}

function Invoke-Fmt {
    & $GoFmt -w .
    Assert-NativeSuccess 'gofmt -w' $LASTEXITCODE
}

function Invoke-Vet {
    & $Go vet ./...
    Assert-NativeSuccess 'go vet' $LASTEXITCODE
}

function Invoke-Test {
    & $Go test ./... -count=1
    Assert-NativeSuccess 'go test' $LASTEXITCODE
}

function Invoke-CheckFormat {
    $fmtOut = @(& $GoFmt -l .)
    Assert-NativeSuccess 'gofmt -l' $LASTEXITCODE
    $bad = @($fmtOut | Where-Object { $_ -and ([string]$_).Trim() })
    if ($bad.Count -gt 0) {
        [Console]::Error.WriteLine('[ERROR] 以下 Go 文件未通过 gofmt 检查，请先运行 pwsh scripts/build.ps1 fmt:')
        foreach ($item in $bad) {
            [Console]::Error.WriteLine([string]$item)
        }
        throw 'gofmt 检查未通过'
    }
    Write-Host '[OK] gofmt -l . 无输出'
}

function Invoke-Check {
    Invoke-CheckFormat
    Invoke-Vet
    Invoke-Test
}

function Invoke-Clean {
    $dist = Join-Path $RepoRoot 'dist'
    Remove-Item -Recurse -Force -Path $dist -ErrorAction SilentlyContinue
    Write-Host "removed $dist"
}

foreach ($action in $actionList) {
    switch ($action) {
        'build' { Invoke-Build }
        'fmt' { Invoke-Fmt }
        'vet' { Invoke-Vet }
        'test' { Invoke-Test }
        'check' { Invoke-Check }
        'clean' { Invoke-Clean }
        default { throw "未处理的动作: $action" }
    }
}
