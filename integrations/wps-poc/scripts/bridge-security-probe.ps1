# Absorb HTTP Bridge 本地攻击面探测（阶段一硬门槛）
# 期望：无 token → 401；evil Origin → 403；合法 token + loopback → 可达。
param(
  [int]$Port = 0,
  [string]$Token = ""
)

$ErrorActionPreference = "Continue"
$cliPortFile = Join-Path $env:APPDATA "absorb-agent\data\cli.port"
$bridgePortFile = Join-Path $env:APPDATA "absorb-agent\bridge.port"
$cliTokenFile = Join-Path $env:APPDATA "absorb-agent\data\bridge.token"
$bridgeTokenFile = Join-Path $env:APPDATA "absorb-agent\bridge.token"

if ($Port -le 0 -and (Test-Path $cliPortFile)) { $Port = [int](Get-Content $cliPortFile -Raw).Trim() }
if ($Port -le 0 -and (Test-Path $bridgePortFile)) { $Port = [int](Get-Content $bridgePortFile -Raw).Trim() }
if (-not $Token -and (Test-Path $cliTokenFile)) { $Token = (Get-Content $cliTokenFile -Raw).Trim() }
if (-not $Token -and (Test-Path $bridgeTokenFile)) { $Token = (Get-Content $bridgeTokenFile -Raw).Trim() }
if ($Port -le 0) { Write-Error "未找到端口；请 -Port <n> 或启动 absorb-cli / 桌面端"; exit 1 }

$base = "http://127.0.0.1:$Port"
$outDir = Join-Path (Split-Path $PSScriptRoot -Parent) "..\..\docs\research\wps-integration\artifacts"
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$report = Join-Path $outDir "bridge-security-probe-$(Get-Date -Format yyyyMMdd-HHmmss).json"
$results = [ordered]@{ port = $Port; hasToken = [bool]$Token; at = (Get-Date).ToUniversalTime().ToString("o"); tests = @() }

function Add-Test($name, $ok, $detail) {
  $script:results.tests += [ordered]@{ name = $name; ok = [bool]$ok; detail = [string]$detail }
}

# 1) 监听地址
$listen = netstat -ano | Select-String "LISTENING" | Select-String ":$Port\s"
$onLoopback = $false
foreach ($line in $listen) {
  if ($line -match "127\.0\.0\.1:$Port") { $onLoopback = $true }
}
Add-Test "listen_loopback_only" $onLoopback ($listen | Out-String).Trim()

# 2) /health 无需 token（发现用）
try {
  $h = Invoke-WebRequest -Uri "$base/health" -UseBasicParsing -TimeoutSec 5
  $jsonOk = $h.Content -match "absorb-agent"
  Add-Test "health_open_json" (($h.StatusCode -eq 200) -and $jsonOk) "status=$($h.StatusCode) body=$($h.Content)"
} catch { Add-Test "health_open_json" $false $_.Exception.Message }

# 3) 无 token 的 /api/ask → 必须 401
try {
  $code = curl.exe -s -o NUL -w "%{http_code}" -X POST "$base/api/ask" -H "Content-Type: application/json" -d "{`"question`":`"x`"}" --max-time 10
  Add-Test "ask_without_token_401" ($code -eq "401") "http_code=$code"
} catch { Add-Test "ask_without_token_401" $false $_.Exception.Message }

# 4) evil Origin + token（若有）→ 必须 403，且不得出现 SSE token/session
$payloadPath = Join-Path (Split-Path $PSScriptRoot -Parent) "..\..\docs\research\wps-integration\ask-poc-payload.json"
if (Test-Path $payloadPath) {
  $payloadPath = (Resolve-Path $payloadPath).Path
  $hdr = @("-H", "Content-Type: application/json", "-H", "Origin: http://evil.local")
  if ($Token) { $hdr += @("-H", "X-Absorb-Bridge-Token: $Token") }
  try {
    $r = & curl.exe -s -N -X POST "$base/api/ask" @hdr --data-binary "@$payloadPath" --max-time 10 2>&1 | Select-Object -First 8
    $leaked = ($r -match "type.:.(token|session)")
    Add-Test "ask_evil_origin_blocked" (-not $leaked) ($r | Out-String).Trim()
  } catch { Add-Test "ask_evil_origin_blocked" $false $_.Exception.Message }
} else {
  Add-Test "ask_evil_origin_blocked" $false "missing ask-poc-payload.json"
}

# 5) evil CORS 预检 → 403 且无 ACAO *
try {
  $opt = curl.exe -s -D - -o NUL -X OPTIONS "$base/api/ask" -H "Origin: http://evil.local" -H "Access-Control-Request-Method: POST" 2>&1
  $forbidden = ($opt -match "HTTP/1\.[01] 403")
  $noStar = -not ($opt -match "Access-Control-Allow-Origin: \*")
  Add-Test "cors_evil_preflight_denied" ($forbidden -and $noStar) ($opt | Out-String).Trim()
} catch { Add-Test "cors_evil_preflight_denied" $false $_.Exception.Message }

# 6) 合法 loopback Origin 预检 → 204 + 反射 Origin
try {
  $opt2 = curl.exe -s -D - -o NUL -X OPTIONS "$base/api/ask" -H "Origin: http://127.0.0.1:3890" -H "Access-Control-Request-Method: POST" 2>&1
  $ok = ($opt2 -match "HTTP/1\.[01] 204") -and ($opt2 -match "Access-Control-Allow-Origin: http://127.0.0.1:3890")
  Add-Test "cors_loopback_preflight_ok" $ok ($opt2 | Out-String).Trim()
} catch { Add-Test "cors_loopback_preflight_ok" $false $_.Exception.Message }

# 7) 超大 body（有 token）→ 期望 413 或非 200 SSE
if ($Token) {
  $big = "{`"question`":`"x`",`"context`":{`"pageMd`":`"$('a' * 5000000)`"}}"
  $tmp = [System.IO.Path]::GetTempFileName()
  Set-Content -Path $tmp -Value $big -Encoding UTF8
  try {
    $r2 = curl.exe -s -o NUL -w "%{http_code}" -X POST "$base/api/ask" -H "Content-Type: application/json" -H "X-Absorb-Bridge-Token: $Token" --data-binary "@$tmp" --max-time 15
    Add-Test "oversized_body_rejected" ($r2 -eq "413" -or $r2 -eq "400" -or $r2 -eq "000") "http_code=$r2"
  } catch { Add-Test "oversized_body_rejected" $true $_.Exception.Message }
  Remove-Item $tmp -Force -ErrorAction SilentlyContinue
} else {
  Add-Test "oversized_body_rejected" $false "skip: no token file"
}

$results | ConvertTo-Json -Depth 6 | Set-Content -Path $report -Encoding UTF8
Write-Host "Wrote $report"
$results.tests | ForEach-Object {
  $d = if ($_.detail) { $_.detail.Substring(0, [Math]::Min(140, $_.detail.Length)) } else { "" }
  Write-Host ("[{0}] {1} — {2}" -f ($(if ($_.ok) { "PASS" } else { "FAIL" })), $_.name, $d)
}
