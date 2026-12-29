# 调用 WPS 本机加载项服务 58890（与 publish.html 相同协议）
param(
  [ValidateSet("version", "list", "enable", "disable", "disableall", "redirect")]
  [string]$Action = "version",
  [string]$Name = "absorb-wps-poc",
  [string]$Url = "http://127.0.0.1:3901/",
  [string]$AddonType = "wps",
  [string]$Online = "true",
  [string]$Version = "0.1.0"
)

$ErrorActionPreference = "Stop"
function Encode-Body($obj) {
  $json = $obj | ConvertTo-Json -Compress
  $bytes = [System.Text.Encoding]::UTF8.GetBytes($json)
  return [Convert]::ToBase64String($bytes)
}

function Invoke-WpsLocal($path, $body) {
  $uri = "http://127.0.0.1:58890$path"
  try {
    return Invoke-WebRequest -Uri $uri -Method POST -Body $body -ContentType "text/plain" -UseBasicParsing -TimeoutSec 8
  } catch {
    return $_
  }
}

switch ($Action) {
  "version" {
    $r = Invoke-WpsLocal "/version" '{}'
    if ($r.StatusCode) { "STATUS=$($r.StatusCode)"; $r.Content } else { "FAIL=$r" }
  }
  "list" {
    $r = Invoke-WpsLocal "/publishlist" '{}'
    if ($r.StatusCode) { "STATUS=$($r.StatusCode)"; $r.Content } else { "FAIL=$r" }
  }
  "redirect" {
    $payload = Encode-Body @{ method = "get"; url = ($Url.TrimEnd('/') + "/ribbon.xml"); data = "" }
    $r = Invoke-WpsLocal "/redirect/runParams" $payload
    if ($r.StatusCode) { "STATUS=$($r.StatusCode)"; $r.Content.Substring(0, [Math]::Min(120, $r.Content.Length)) } else { "FAIL=$r" }
  }
  default {
    $cmd = $Action
    $payload = Encode-Body @{
      cmd = $cmd
      name = $Name
      url = $Url
      addonType = $AddonType
      online = $Online
      version = $Version
    }
    $r = Invoke-WpsLocal "/deployaddons/runParams" $payload
    if ($r.StatusCode) { "STATUS=$($r.StatusCode)"; $r.Content } else { "FAIL=$r" }
  }
}
