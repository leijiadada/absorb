# Build integrations/wps and copy artifacts to build/bin/wps-addon for desktop scheme B.
# vite outDir is dist/; wpsjs online layout expects wps-addon-build/ (mirrors wpsjs build).
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$wps = Join-Path $root 'integrations\wps'
$dest = Join-Path $root 'build\bin\wps-addon'
$dist = Join-Path $wps 'dist'
$addonBuild = Join-Path $wps 'wps-addon-build'

if (-not (Test-Path (Join-Path $wps 'package.json'))) {
  Write-Error "[pack-wps] missing $wps\package.json"
  exit 1
}

Push-Location $wps
try {
  if (-not (Test-Path 'node_modules')) {
    Write-Host '[pack-wps] npm ci'
    npm ci
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
  }
  Write-Host '[pack-wps] npm run build'
  npm run build
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
  if (-not (Test-Path (Join-Path $dist 'ribbon.xml'))) {
    Write-Error '[pack-wps] dist/ribbon.xml missing after vite build'
    exit 1
  }
  if (Test-Path $addonBuild) {
    Remove-Item $addonBuild -Recurse -Force
  }
  Copy-Item $dist $addonBuild -Recurse
  if (Test-Path $dest) {
    Remove-Item $dest -Recurse -Force
  }
  New-Item -ItemType Directory -Force -Path (Split-Path $dest) | Out-Null
  Copy-Item $addonBuild $dest -Recurse
  Write-Host ("[pack-wps] wps-addon-build + copied -> " + $dest)
} finally {
  Pop-Location
}
