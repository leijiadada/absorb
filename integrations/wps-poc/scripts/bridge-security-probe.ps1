# Absorb HTTP Bridge 本地攻击面探测（P0.5）
# 用法：在 absorb-cli 或桌面端桥已启动时运行本脚本。
param(
  [int]$Port = 0
)

$ErrorActionPreference = "Continue"
$cliPortFile = Join-Path $env:APPDATA "absorb-agent\data\cli.port"
$bridgePortFile = Join-Path $env:APPDATA "absorb-agent\bridge.port"

if ($Port -le 0 -and (Test-Path $cliPortFile)) { $Port = [int](Get-Content $cliPortFile -Raw).Trim() }
if ($Port -le 0 -and (Test-Path $bridgePortFile)) { $Port = [int](Get-Content $bridgePortFile -Raw).Trim() }
if ($Port -le 0) { Write-Error "未找到端口；请 -Port <n> 或启动 absorb-cli"; exit 1 }

$base = "http://127.0.0.1:$Port"
$outDir = Join-Path (Split-Path $PSScriptRoot -Parent) "..\..\docs\research\wps-integration\artifacts"
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$report = Join-Path $outDir "bridge-security-probe-$(Get-Date -Format yyyyMMdd-HHmmss).json"
$results = [ordered]@{ port = $Port; at = (Get-Date).ToUniversalTime().ToString("o"); tests = @() }

function Add-Test($name, $ok, $detail) {
  $script:results.tests += [ordered]@{ name = $name; ok = $ok; detail = $detail }
}

# 1) 监听地址
$listen = netstat -ano | Select-String "LISTENING" | Select-String ":$Port\s"
$onLoopback = $false
foreach ($line in $listen) {
  if ($line -match "127\.0\.0\.1:$Port") { $onLoopback = $true }
}
Add-Test "listen_loopback_only" $onLoopback ($listen | Out-String).Trim()

# 2) /health 无鉴权
try {
  $h = Invoke-WebRequest -Uri "$base/health" -UseBasicParsing -TimeoutSec 5
  Add-Test "health_no_auth" ($h.StatusCode -eq 200) "status=$($h.StatusCode) body=$($h.Content)"
} catch { Add-Test "health_no_auth" $false $_.Exception.Message }

# 3) 恶意 Origin + /api/ask（应成功 = 风险）
$payloadPath = Join-Path (Split-Path $PSScriptRoot -Parent) "..\..\docs\research\wps-integration\ask-poc-payload.json"
$payloadPath = (Resolve-Path $payloadPath).Path
try {
  $r = curl.exe -s -N -X POST "$base/api/ask" -H "Content-Type: application/json" -H "Origin: http://evil.local" --data-binary "@$payloadPath" 2>&1 | Select-Object -First 5
  $ok = ($r -match "type.:.(token|session)")
  Add-Test "ask_cross_origin_sse" $ok ($r | Out-String).Trim()
} catch { Add-Test "ask_cross_origin_sse" $false $_.Exception.Message }

# 4) 超大 body（观察是否拒绝/超时）
$big = "{`"question`":`"x`",`"context`":{`"pageMd`":`"$('a' * 500000)`"}}"
$tmp = [System.IO.Path]::GetTempFileName()
Set-Content -Path $tmp -Value $big -Encoding UTF8
try {
  $r2 = curl.exe -s -o NUL -w "%{http_code}" -X POST "$base/api/ask" -H "Content-Type: application/json" --data-binary "@$tmp" --max-time 15
  Add-Test "oversized_body_http" $true "http_code=$r2 (无专用 413 则可能直达 handler)"
} catch { Add-Test "oversized_body_http" $false $_.Exception.Message }
Remove-Item $tmp -Force -ErrorAction SilentlyContinue

# 5) CORS 预检
try {
  $opt = curl.exe -s -D - -o NUL -X OPTIONS "$base/api/ask" -H "Origin: http://evil.local" -H "Access-Control-Request-Method: POST" 2>&1 | Select-String -Pattern "HTTP/|Access-Control"
  Add-Test "cors_preflight_acao_star" ($opt -match "Access-Control-Allow-Origin: \*") ($opt | Out-String).Trim()
} catch { Add-Test "cors_preflight" $false $_.Exception.Message }

$results | ConvertTo-Json -Depth 6 | Set-Content -Path $report -Encoding UTF8
Write-Host "Wrote $report"
$results.tests | ForEach-Object { Write-Host ("[{0}] {1} — {2}" -f ($(if($_.ok){"OK"}else{"FAIL"})), $_.name, $_.detail.Substring(0,[Math]::Min(120,$_.detail.Length))) }