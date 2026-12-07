# 构建飞牛 fnOS 应用包（.fpk）
# 用法：
#   powershell -ExecutionPolicy Bypass -File packaging\build-fpk.ps1            # 同时构建 x86 与 arm
#   powershell -ExecutionPolicy Bypass -File packaging\build-fpk.ps1 -Arch amd64
# 产物：dist\fnFastSearch-<version>-<x86|arm>.fpk（--nosign 本地调试包，不可上架）
# 说明：Windows 无执行位，fnpack 产出的 cmd/* 与 bin/fnsearch 为 0666，
#       故构建后统一用 packaging\tools\fpkfix 修正为 0755。
param(
  [ValidateSet('both','amd64','arm64')]
  [string]$Arch = 'both'
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$src  = Join-Path $root 'packaging\fnos'
$dist = Join-Path $root 'dist'
New-Item -ItemType Directory -Force -Path $dist | Out-Null

# 版本号取自 manifest
$manifest = Get-Content (Join-Path $src 'manifest') -Raw
$version = ([regex]::Match($manifest, '(?m)^version=(.+)$')).Groups[1].Value.Trim()

# fnpack 工具（缺失时从官方下载）
$fnpackDir = Join-Path $root '.temp\fnpack'
$fnpack = Join-Path $fnpackDir 'fnpack.exe'
if (-not (Test-Path $fnpack)) {
  New-Item -ItemType Directory -Force -Path $fnpackDir | Out-Null
  $ProgressPreference = 'SilentlyContinue'
  Write-Host '下载 fnpack ...'
  Invoke-WebRequest -Uri 'https://static2.fnnas.com/fnpack/fnpack-1.3.4-windows-amd64' -OutFile $fnpack -TimeoutSec 180
}

$env:GOPROXY = 'https://goproxy.cn,direct'
$targets = if ($Arch -eq 'both') { @('amd64','arm64') } else { @($Arch) }

foreach ($a in $targets) {
  $label = if ($a -eq 'amd64') { 'x86' } else { 'arm' }
  $stage = $src
  if ($a -ne 'amd64') {
    $stage = Join-Path $root ".temp\fnos-$a"
    if (Test-Path $stage) { Remove-Item $stage -Recurse -Force }
    Copy-Item $src $stage -Recurse -Force
    $mf = Join-Path $stage 'manifest'
    $txt = ([IO.File]::ReadAllText($mf, [Text.Encoding]::UTF8)) -replace '(?m)^platform=.*$', 'platform=arm'
    [IO.File]::WriteAllText($mf, $txt, (New-Object Text.UTF8Encoding $false))
  }

  Write-Host "[$label] 交叉编译 linux/$a ..."
  $env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = $a
  $bin = Join-Path $stage 'app\bin\fnsearch'
  & go build -trimpath -ldflags '-s -w' -o $bin (Join-Path $root 'cmd\fnsearch')
  if ($LASTEXITCODE -ne 0) { throw "go build 失败（$a）" }
  Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED

  # Git Windows 检出可能把 shell 脚本转成 CRLF；fnOS 生命周期脚本必须 LF + UTF-8 无 BOM。
  Get-ChildItem (Join-Path $stage 'cmd') -File | ForEach-Object {
    $text = [IO.File]::ReadAllText($_.FullName, [Text.Encoding]::UTF8)
    $text = $text.Replace("`r`n", "`n").Replace("`r", "`n")
    [IO.File]::WriteAllText($_.FullName, $text, (New-Object Text.UTF8Encoding $false))
  }

  Write-Host "[$label] fnpack build --nosign ..."
  Push-Location $stage
  try {
    & $fnpack build --nosign
    if ($LASTEXITCODE -ne 0) { throw "fnpack build 失败（$a）" }
  } finally { Pop-Location }

  $raw = Join-Path $stage 'fnFastSearch.fpk'
  $out = Join-Path $dist "fnFastSearch-$version-$label.fpk"
  Push-Location $root
  try {
    & go run .\packaging\tools\fpkfix $raw $out
    if ($LASTEXITCODE -ne 0) { throw "权限修正失败（$a）" }
  } finally { Pop-Location }
  Remove-Item $raw -Force
  Write-Host "[$label] 完成：$out"
}

Get-ChildItem $dist -Filter *.fpk | Select-Object Name, Length