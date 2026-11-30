param()

# v0.9.1 集成冒烟：Webhook 管理/测试投递、异步审计导出（创建→轮询→下载）、密钥不泄露。
# 兼容 Windows PowerShell 5.1 / PowerShell 7 / Linux；文件保持 UTF-8 BOM + LF。
# 需要 API 已在 127.0.0.1:48080 运行，且 .env 中有管理员凭证。

$ErrorActionPreference = 'Stop'
$base = 'http://127.0.0.1:48080'
$operatorPath = 'cp-7f3c'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path

$envMap = @{}
Get-Content (Join-Path $repoRoot '.env') | ForEach-Object {
  if ($_ -match '^([^#=]+)=(.*)$') { $envMap[$matches[1]] = $matches[2] }
}
$adminUser = if ($envMap['ADMIN_USERNAME']) { $envMap['ADMIN_USERNAME'] } else { 'admin' }
$adminPass = if ($envMap['ADMIN_PASSWORD']) { $envMap['ADMIN_PASSWORD'] } else { 'admin' }

$result = [ordered]@{
  health          = $null
  webhook_read    = $false
  webhook_manage  = $false
  created         = $false
  test_status     = $null
  test_error      = $null
  secret_len      = 0
  list_leaks      = $false
  job_created     = $false
  job_status      = $null
  job_attempts    = 0
  job_rows        = 0
  download_bytes  = 0
  download_ok     = $false
  job_listed      = $false
  health_ok       = $false
  soft_deleted    = $false
  audit_kept      = $false
  deleted         = $false
  pass            = $false
}

$webhookId = $null
try {
  $health = Invoke-RestMethod -Method Get -Uri "$base/readyz"
  $result.health = $health.status

  $login = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/login" -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ username = $adminUser; password = $adminPass } | ConvertTo-Json)))
  $token = $login.access_token
  $headers = @{ Authorization = "Bearer $token" }

  $session = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/session" -Headers $headers
  $result.webhook_read = @($session.permissions) -contains 'webhook.read'

  $opsHealth = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/ops/health" -Headers $headers
  $healthNames = @($opsHealth.PSObject.Properties.Name)
  $result.health_ok = ($healthNames -contains 'dead_webhooks') -and ($healthNames -contains 'failed_exports') -and ($healthNames -contains 'overdue_tickets')
  $result.webhook_manage = @($session.permissions) -contains 'webhook.manage'

  $created = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{
    name = "qa-webhook-$([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds())"
    url = 'https://example.com/nover-webhook-smoke'
    events = @('refund.applied')
    description = 'v0.9.1 QA smoke'
  } | ConvertTo-Json -Depth 5)))
  $webhookId = $created.webhook.id
  $result.created = [bool]$webhookId
  $result.secret_len = $created.secret.Length

  $test = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks/$webhookId/test" -Headers $headers
  $result.test_status = $test.status_code
  $result.test_error = $test.error
  if (-not $test.ok -and -not $test.error) { throw 'test delivery failed without an error message' }

  $list = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers
  $listJson = $list | ConvertTo-Json -Depth 8
  $result.list_leaks = ($listJson -match 'secret')

  $job = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/audit-exports" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ format = 'csv' } | ConvertTo-Json)))
  $result.job_created = [bool]$job.id
  $status = $null
  for ($i = 0; $i -lt 40; $i++) {
    Start-Sleep -Milliseconds 750
    $status = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/audit-exports/$($job.id)" -Headers $headers
    if ($status.status -eq 'DONE' -or $status.status -eq 'FAILED') { break }
  }
  $result.job_status = $status.status
  $result.job_attempts = $status.attempts
  if ($status.status -ne 'DONE') { throw "async export did not finish: $($status.status) $($status.last_error)" }
  $result.job_rows = $status.result.rows

  $body = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/audit-exports/$($job.id)/download" -Headers $headers
  $text = [string]$body
  $result.download_bytes = [Text.Encoding]::UTF8.GetByteCount($text)
  $result.download_ok = ($result.download_bytes -gt 0)

  $exportList = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/audit-exports?limit=10" -Headers $headers
  $listed = @($exportList.items) | Where-Object { $_.id -eq $job.id }
  $result.job_listed = [bool]$listed -and [bool]$listed.created_at

  $deletedId = $webhookId
  Invoke-RestMethod -Method Delete -Uri "$base/api/v1/$operatorPath/webhooks/$webhookId" -Headers $headers | Out-Null
  $webhookId = $null
  $result.deleted = $true

  $endpointsAfter = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers
  $result.soft_deleted = -not (@($endpointsAfter.items) | Where-Object { $_.id -eq $deletedId })
  $auditAfter = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/audit-events?resource_type=webhook&resource_id=$deletedId" -Headers $headers
  $result.audit_kept = @($auditAfter.items).Count -gt 0

  $result.pass = $result.health -eq 'ready' -and $result.webhook_read -and $result.webhook_manage -and
    $result.created -and ($result.secret_len -eq 64) -and (-not $result.list_leaks) -and
    $result.health_ok -and $result.job_created -and ($result.job_status -eq 'DONE') -and ($result.job_rows -gt 0) -and
    $result.download_ok -and $result.job_listed -and $result.soft_deleted -and $result.audit_kept -and $result.deleted
} catch {
  $result.error = $_.Exception.Message
  throw
} finally {
  if ($webhookId) {
    try {
      $login2 = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/login" -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ username = $adminUser; password = $adminPass } | ConvertTo-Json)))
      Invoke-RestMethod -Method Delete -Uri "$base/api/v1/$operatorPath/webhooks/$webhookId" -Headers @{ Authorization = "Bearer $($login2.access_token)" } | Out-Null
    } catch { }
  }
  $result | ConvertTo-Json -Depth 5
}

if (-not $result.pass) { exit 1 }
