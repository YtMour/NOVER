import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 租户安全开关（v0.8.0 强制 MFA）。类型写在本模块内，避免与
// console/src/types.ts 的并行写入冲突；端点前缀复用 OPERATOR_API_PATH。
//
// 契约：
//   GET /security  （settings.read）   → 200 {require_mfa, mfa_enabled}
//   PUT /security  （settings.manage） → 200 {require_mfa, mfa_enabled}
//     409 mfa_required_self：操作者本人还没启用 MFA，关闭开关前会把自己锁死
//     400 invalid_security_settings：body 缺少 require_mfa
//     403 operator_permission_required：角色没有对应权限
// mfa_enabled 永远指当前操作者，用来解释开关为什么保存不了。

export type TenantSecuritySettings = {
  require_mfa: boolean
  mfa_enabled: boolean
}

function securityEndpoint() {
  return `/api/v1/${OPERATOR_API_PATH}/security`
}

export function loadTenantSecuritySettings(token: string) {
  return request<TenantSecuritySettings>(securityEndpoint(), { headers: withBearer(token) })
}

export function saveTenantSecuritySettings(token: string, requireMfa: boolean) {
  const payload = z.object({ require_mfa: z.boolean() }).parse({ require_mfa: requireMfa })
  return request<TenantSecuritySettings>(securityEndpoint(), {
    method: 'PUT',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}
