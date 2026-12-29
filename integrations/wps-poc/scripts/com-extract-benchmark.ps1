# WordOpenXML / Range.Text 基准（COM，非 Task Pane JS API）
# 标注：本脚本仅用于体积/耗时对比；Task Pane 验收见 runtime-env 探针。
param(
  [string]$DocPath = ""
)

$ErrorActionPreference = "Stop"
$pocRoot = Split-Path $PSScriptRoot -Parent
if (-not $DocPath) {
  $DocPath = Join-Path $pocRoot "test-documents\01-mixed-probe.docx"
}
$DocPath = (Resolve-Path $DocPath).Path
$outDir = Join-Path $pocRoot "..\..\docs\research\wps-integration\artifacts"
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$outFile = Join-Path $outDir "document-extract-benchmark-com.json"

$progIds = @("Kwps.Application", "wps.Application", "Word.Application")
$app = $null
foreach ($id in $progIds) {
  try { $app = New-Object -ComObject $id; if ($app) { break } } catch { }
}
if (-not $app) { throw "无法创建 COM Word/WPS Application" }

$app.Visible = $false
$doc = $app.Documents.Open($DocPath)
try {
  $sw = [System.Diagnostics.Stopwatch]::StartNew()
  $fullText = $doc.Range().Text
  $sw.Stop()
  $textMs = $sw.ElapsedMilliseconds
  $textLen = $fullText.Length

  $sw.Restart()
  $docXml = $doc.WordOpenXML
  $sw.Stop()
  $docXmlMs = $sw.ElapsedMilliseconds
  $docXmlLen = $docXml.Length

  $sw.Restart()
  $sel = $app.Selection
  $sel.SetRange(0, [Math]::Min(40, $doc.Range().End))
  $selXml = $sel.Range.WordOpenXML
  $sw.Stop()
  $selXmlMs = $sw.ElapsedMilliseconds
  $selXmlLen = $selXml.Length

  $row = [ordered]@{
    at = (Get-Date).ToUniversalTime().ToString("o")
    surface = "windows-com"
    progid = $app.GetType().InvokeMember("Name", "GetProperty", $null, $app, $null) 2>$null
    document = Split-Path $DocPath -Leaf
    path = $DocPath
    rangeText = @{ ok = $true; len = $textLen; ms = $textMs; preview = $fullText.Substring(0, [Math]::Min(200, $textLen)).Replace("`r", "\r") }
    documentWordOpenXML = @{ ok = $true; len = $docXmlLen; ms = $docXmlMs; hasTable = ($docXml -match "w:tbl"); hasHeading = ($docXml -match "Heading|outlineLvl") }
    selectionWordOpenXML = @{ ok = ($selXmlLen -gt 0); len = $selXmlLen; ms = $selXmlMs }
    ratioXmlOverText = if ($textLen -gt 0) { [Math]::Round($docXmlLen / $textLen, 2) } else { $null }
  }
  $existing = @()
  if (Test-Path $outFile) {
    try { $existing = Get-Content $outFile -Raw | ConvertFrom-Json } catch { $existing = @() }
  }
  if ($existing -isnot [System.Array]) { $existing = @($existing) }
  $existing += $row
  $existing | ConvertTo-Json -Depth 8 | Set-Content $outFile -Encoding UTF8
  Write-Host "Updated $outFile"
  $row | ConvertTo-Json -Depth 6
} finally {
  $doc.Close($false) | Out-Null
  $app.Quit() | Out-Null
  [System.Runtime.Interopservices.Marshal]::ReleaseComObject($doc) | Out-Null
  [System.Runtime.Interopservices.Marshal]::ReleaseComObject($app) | Out-Null
}