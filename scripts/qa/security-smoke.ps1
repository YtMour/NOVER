param()

# v0.9.1 安全冒烟：认证/伪造令牌、Webhook 输入校验、密钥不泄露、异常请求体、请求 ID、登录限流。
# 兼容 Windows PowerShell 5.1 / PowerShell 7 / Linux；文件保持 UTF-8 BOM + LF。
# 需要 API 已在 127.0.0.1:48080 运行，且 .env 中有管理员凭证。最后一项会触发登录限流，
# 之后的登录会短暂返回 429，这是预期行为。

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

function Request([string]$method, [string]$path, $headers = $null) {
  $params = @{ Method = $method; Uri = "$base$path" }
  if ($headers) { $params.Headers = $headers }
  Invoke-RestMethod @params
}

function StatusOf([scriptblock]$block) {
  try { & $block | Out-Null; return 200 } catch { if ($_.Exception.Response) { return [int]$_.Exception.Response.StatusCode } return 0 }
}

function CodeOf([scriptblock]$block) {
  try { & $block | Out-Null; return 'success' } catch {
    if ($_.ErrorDetails.Message) { try { return ($_.ErrorDetails.Message | ConvertFrom-Json).code } catch { } }
    return 'http_error'
  }
}

$result = [ordered]@{
  unauth_status         = $null
  unauth_code           = $null
  forged_status         = $null
  forged_code           = $null
  http_webhook_status   = $null
  http_webhook_code     = $null
  unknown_event_status  = $null
  unknown_event_code    = $null
  secret_leak           = $false
  bad_export_status     = $null
  bad_export_code       = $null
  oversized_status      = $null
  request_id_present    = $false
  rate_limit_status     = $null
  rate_limit_header     = $null
  private_https_status   = $null
  private_https_code     = $null
  pass                  = $false
}

$webhookId = $null
try {
  $authHeaders = @{ Authorization = 'Bearer definitely-not-a-session' }
  $result.unauth_status = StatusOf { Request 'Get' "/api/v1/$operatorPath/webhooks" }
  $result.forged_status = StatusOf { Request 'Get' "/api/v1/$operatorPath/webhooks" $authHeaders }
  $result.unauth_code = CodeOf { Request 'Get' "/api/v1/$operatorPath/webhooks" }
  $result.forged_code = CodeOf { Request 'Get' "/api/v1/$operatorPath/webhooks" $authHeaders }

  $login = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/login" -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ username = $adminUser; password = $adminPass } | ConvertTo-Json)))
  $headers = @{ Authorization = "Bearer $($login.access_token)" }

  $result.http_webhook_status = StatusOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'insecure'; url = 'http://example.com/hook'; events = @('refund.applied') } | ConvertTo-Json)))
  }
  $result.http_webhook_code = CodeOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'insecure'; url = 'http://example.com/hook'; events = @('refund.applied') } | ConvertTo-Json)))
  }
  $result.unknown_event_status = StatusOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'bad-event'; url = 'https://example.com/hook'; events = @('unknown.event') } | ConvertTo-Json)))
  }
  $result.unknown_event_code = CodeOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'bad-event'; url = 'https://example.com/hook'; events = @('unknown.event') } | ConvertTo-Json)))
  }

  $created = Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'security-smoke'; url = 'https://example.com/security-smoke'; events = @('refund.applied') } | ConvertTo-Json)))
  $webhookId = $created.webhook.id
  $list = Invoke-RestMethod -Method Get -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers
  $listJson = $list | ConvertTo-Json -Depth 8
  $result.secret_leak = ($listJson -match 'secret') -or ($listJson -match 'cipher')

  $result.bad_export_status = StatusOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/audit-exports" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes('not-json'))
  }
  $result.bad_export_code = CodeOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/audit-exports" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes('not-json'))
  }

  $bigBody = '{"username":"' + ('a' * 2000000) + '","password":"x"}'
  $result.oversized_status = StatusOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/login" -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes($bigBody))
  }

  $sessionResponse = Invoke-WebRequest -Method Get -Uri "$base/api/v1/$operatorPath/session" -Headers $headers -UseBasicParsing
  $result.request_id_present = [bool]$sessionResponse.Headers['X-Request-Id']

  $result.private_https_status = StatusOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'private-https'; url = 'https://10.0.0.1/hook'; events = @('refund.applied') } | ConvertTo-Json)))
  }
  $result.private_https_code = CodeOf {
    Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/webhooks" -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ name = 'private-https'; url = 'https://10.0.0.1/hook'; events = @('refund.applied') } | ConvertTo-Json)))
  }

  Invoke-RestMethod -Method Delete -Uri "$base/api/v1/$operatorPath/webhooks/$webhookId" -Headers $headers | Out-Null
  $webhookId = $null

  for ($i = 0; $i -lt 35; $i++) {
    try {
      Invoke-RestMethod -Method Post -Uri "$base/api/v1/$operatorPath/login" -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ username = $adminUser; password = 'wrong-password' } | ConvertTo-Json))) | Out-Null
    } catch {
      if ($_.Exception.Response) {
        $result.rate_limit_status = [int]$_.Exception.Response.StatusCode
        $result.rate_limit_header = [string]$_.Exception.Response.Headers['Retry-After']
        if ($result.rate_limit_status -eq 429) { break }
      }
    }
  }

  $result.pass = ($result.unauth_status -eq 401) -and ($result.forged_status -eq 401) -and
    ($result.http_webhook_status -eq 400) -and ($result.http_webhook_code -eq 'invalid_webhook') -and
    ($result.unknown_event_status -eq 400) -and ($result.unknown_event_code -eq 'invalid_webhook') -and
    (-not $result.secret_leak) -and ($result.bad_export_status -eq 400) -and ($result.bad_export_code -eq 'invalid_json') -and
    ($result.oversized_status -ne 200) -and ($result.oversized_status -ne 500) -and
    $result.request_id_present -and ($result.rate_limit_status -eq 429) -and ($result.rate_limit_header -ne '') -and
    ($result.private_https_status -eq 400) -and ($result.private_https_code -eq 'invalid_webhook')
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
