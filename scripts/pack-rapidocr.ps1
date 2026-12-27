<#
.SYNOPSIS
将上游 RapidOCR-json（Windows x64 解压目录）重打包为 .zip 并生成 releases/ocr.json。

.EXAMPLE
.\scripts\pack-rapidocr.ps1 `
  -SourceDir "D:\tools\RapidOCR-json_v0.2.0" `
  -Version "v0.2.0-ppocrv4-1" `
  -Tag "ocr-v0.2.0" `
  -Repo "leijiadada/absorb"
#>
param(
  [Parameter(Mandatory = $true)]
  [string]$SourceDir,

  [string]$Version = "v0.2.0-ppocrv4-1",
  [string]$Tag = "ocr-v0.2.0",
  [string]$Repo = "leijiadada/absorb",
  [string]$OutDir = "build/bin",
  [string]$ManifestPath = "releases/ocr.json"
)

$ErrorActionPreference = "Stop"

$src = (Resolve-Path $SourceDir).Path
$entryName = @("RapidOCR-json.exe", "RapidOCR_json.exe") | Where-Object { Test-Path (Join-Path $src $_) } | Select-Object -First 1
if (-not $entryName) {
  throw "在 $src 中未找到 RapidOCR-json.exe 或 RapidOCR_json.exe"
}
if (-not (Test-Path (Join-Path $src "models"))) {
  throw "在 $src 中未找到 models 目录"
}

if (-not (Test-Path $OutDir)) {
  New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
}

$zipName = "rapidocr-$Version-win-x64.zip"
$zipPath = Join-Path (Resolve-Path $OutDir).Path $zipName
if (Test-Path $zipPath) {
  Remove-Item $zipPath -Force
}

Write-Host "[pack-rapidocr] compressing $src -> $zipPath ..."
Compress-Archive -Path (Join-Path $src "*") -DestinationPath $zipPath -CompressionLevel Optimal

$sha256 = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
$size = (Get-Item $zipPath).Length
$downloadUrl = "https://github.com/$Repo/releases/download/$Tag/$zipName"

$manifest = [ordered]@{
  component = "rapidocr"
  version   = $Version
  notes_url = "https://github.com/$Repo/releases/tag/$Tag"
  artifacts = @(
    [ordered]@{
      os     = "windows"
      arch   = "amd64"
      name   = $zipName
      urls   = @($downloadUrl)
      sha256 = $sha256
      size   = $size
      entry  = $entryName
    }
  )
}

$manifestDir = Split-Path -Parent $ManifestPath
if ($manifestDir -and -not (Test-Path $manifestDir)) {
  New-Item -ItemType Directory -Path $manifestDir -Force | Out-Null
}
$json = $manifest | ConvertTo-Json -Depth 6
[System.IO.File]::WriteAllText((Join-Path (Get-Location).Path $ManifestPath), $json + "`n", [System.Text.UTF8Encoding]::new($false))

Write-Host "[pack-rapidocr] done!"
Write-Host "  zip     : $zipPath"
Write-Host "  size    : $size bytes ($([math]::Round($size / 1MB, 2)) MB)"
Write-Host "  sha256  : $sha256"
Write-Host "  manifest: $ManifestPath"
Write-Host ""
Write-Host "下一步：将 $zipName 上传至 GitHub Release tag '$Tag'，并提交更新后的 $ManifestPath。"
