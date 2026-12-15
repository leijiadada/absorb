# Build integrations/wps and copy artifacts to build/bin/wps-addon for desktop scheme B.
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$wps = Join-Path $root 'integrations\wps'
$dest = Join-Path $root 'build\bin\wps-addon'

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
  $build = Join-Path $wps 'wps-addon-build'
  if (-not (Test-Path (Join-Path $build 'ribbon.xml'))) {
    Write-Error '[pack-wps] wps-addon-build/ribbon.xml missing after build'
    exit 1
  }
  if (Test-Path $dest) {
    Remove-Item $dest -Recurse -Force
  }
  New-Item -ItemType Directory -Force -Path (Split-Path $dest) | Out-Null
  Copy-Item $build $dest -Recurse
  Write-Host ("[pack-wps] copied -> " + $dest)
} finally {
  Pop-Location
}
