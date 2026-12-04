export type ProductUpdatePolicy = 'LIFETIME' | 'TILL_DATE' | 'CURRENT_ONLY'

export type Product = {
  id: string
  tenant_id?: string
  tenant_name?: string
  owner_user_id?: string
  owner_name?: string
  name: string
  description: string
  detail: string
  status: 'DRAFT' | 'ACTIVE' | 'ARCHIVED'
  current_release_version?: string
  current_release_changelog?: string
  asset_count?: number
  images?: ProductImage[]
  highlights?: string[]
  license_terms?: string
  requirements?: string
  support_period?: string
  update_policy?: ProductUpdatePolicy
  update_until?: string | null
}

export type ProductRelease = {
  id: string
  tenant_id: string
  product_id: string
  version: string
  changelog: string
  status: 'DRAFT' | 'PUBLISHED' | 'ARCHIVED'
  created_by: string
  creator_name: string
  asset_count: number
  published_at: string | null
  created_at: string
  updated_at: string
}

export type ProductDraftInput = Pick<Product, 'name' | 'description' | 'detail'> & {
  highlights: string[]
  license_terms: string
  requirements: string
  support_period: string
  update_policy: ProductUpdatePolicy
  update_until: string | null
}

export type ProductImage = {
  id: string
  url: string
  alt_text: string
  mime_type: string
  size_bytes: number
}

export type Asset = {
  id: string
  product_id: string
  release_id?: string
  release_version?: string
  file_name: string
  mime_type: string
  size_bytes: number
  sha256: string
  created_at?: string
}

export type Delivery = {
  entitlement_id: string
  valid_until: string
  max_downloads?: number
  downloads_used?: number
  product: Product
  assets: Asset[]
}

export type ProductList = { items: Product[] }
export type OperatorSession = {
  user_id: string
  username: string
  display_name: string
  platform_role: '' | 'PLATFORM_OWNER' | 'PLATFORM_SUPPORT' | 'PLATFORM_AUDITOR'
  membership_id: string
  tenant_id: string
  tenant_name: string
  tenant_slug: string
  role: 'OWNER' | 'ADMIN' | 'EDITOR' | 'FULFILLMENT' | 'ANALYST'
  membership_status: 'PENDING' | 'ACTIVE' | 'SUSPENDED'
  application_id?: string
  application_status?: 'PENDING' | 'REVIEWING' | 'APPROVED' | 'REJECTED'
  permissions: string[]
}

export type OperatorLoginSuccess = { access_token: string; expires_at: string; session: OperatorSession }
// A password-only sign-in for an MFA-enabled account returns a short-lived
// challenge instead of an access token; the second step trades it for a session.
export type OperatorLoginMfaChallenge = { mfa_required: true; challenge_token: string; expires_at: string }
export type OperatorLoginResponse = OperatorLoginSuccess | OperatorLoginMfaChallenge

export type MfaStatus = {
  enabled: boolean
  enabled_at?: string | null
  recovery_codes_remaining: number
}

export type MfaSetupResponse = {
  secret: string
  otpauth_url: string
  recovery_codes: string[]
}

export type TenantMember = {
  membership_id: string
  user_id: string
  username: string
  display_name: string
  role: OperatorSession['role']
  platform_role: OperatorSession['platform_role']
  status: 'PENDING' | 'ACTIVE' | 'SUSPENDED'
  joined_at: string
  last_active_at: string | null
}

export type MemberCreateInput = {
  username: string
  display_name: string
  password: string
  role: Exclude<OperatorSession['role'], 'OWNER'>
}

export type MemberPatchInput = {
  role?: Exclude<OperatorSession['role'], 'OWNER'>
  status?: 'ACTIVE' | 'SUSPENDED'
}

export type InvitationKind = 'INVITE' | 'PASSWORD_RESET'
export type InvitationStatus = 'PENDING' | 'USED' | 'EXPIRED' | 'REVOKED'

export type MemberInvitation = {
  id: string
  kind: InvitationKind
  username: string
  display_name: string
  role: OperatorSession['role']
  status: InvitationStatus
  expires_at: string
  created_at: string
}

export type MemberInvitationInput = {
  username: string
  display_name: string
  role: Exclude<OperatorSession['role'], 'OWNER'>
}

export type MemberInvitationCreated = {
  id: string
  kind: 'INVITE'
  username: string
  display_name: string
  role: Exclude<OperatorSession['role'], 'OWNER'>
  token: string
  expires_at: string
}

export type MemberPasswordResetCreated = {
  id: string
  kind: 'PASSWORD_RESET'
  username: string
  token: string
  expires_at: string
}

export type InvitationAcceptResponse = {
  kind: InvitationKind
  username: string
}

export type CodeAction = 'SUSPEND' | 'RESUME' | 'REVOKE' | 'REFUND'
export type AdminActivity = {
  code_id: string
  product_id: string
  product_name: string
  code_suffix: string
  code_status: string
  external_order_ref: string
  code_expires_at: string
  redeemed_at: string | null
  entitlement_until: string | null
  downloads_issued: number
  download_events: number
  refund_source: '' | 'MANUAL' | 'WEBHOOK'
  refund_reason: string
  refunded_at: string | null
}
export type AdminActivitySummary = {
  total_codes: number
  redeemed_codes: number
  download_events: number
  products: Array<{ product_id: string; codes: number; redeemed: number; download_events: number }>
}
export type AdminActivityResponse = { items: AdminActivity[]; summary: AdminActivitySummary }
export type RedeemResponse = { access_token: string; product_id: string }
export type DownloadTicket = { url: string; expires_at: string }

export type JoinApplication = {
  id: string
  tenant_id?: string
  operator_user_id?: string
  organization_name: string
  contact_name: string
  email: string
  desired_username: string
  use_case: string
  status: 'PENDING' | 'REVIEWING' | 'APPROVED' | 'REJECTED'
  reviewer: string
  reviewed_at: string | null
  created_at: string
  updated_at: string
}

export type PlatformSettings = {
  deployment_mode: 'COLOCATED' | 'SPLIT_ORIGIN' | 'SPLIT_APPS'
  storefront_url: string
  console_url: string
  api_base_url: string
  operator_web_path: string
  operator_api_path: string
  updated_at: string
}

export type OperatorSessionInfo = {
  id: string
  tenant_name: string
  created_at: string
  last_seen_at: string
  expires_at: string
  current: boolean
}

export type OperatorSessionsResponse = {
  current_session_id: string
  items: OperatorSessionInfo[]
}

export type AuditEvent = {
  id: string
  actor: string
  action: string
  resource_type: string
  resource_id: string
  metadata: unknown
  created_at: string
}

export type AuditEventList = {
  items: AuditEvent[]
  total: number
  limit: number
  offset: number
  has_more: boolean
}

export type AuditEventQuery = {
  limit?: number
  offset?: number
  action?: string
  resource_type?: string
  resource_id?: string
}

// 公开构建元数据（GET /api/v1/meta）。
export type Meta = {
  name: string
  version: string
  commit: string
  built_at: string
  environment: string
  schema_version?: string
}

// 运营系统状态（GET /api/v1/{operator API}/system/status，settings.read）。
export type SystemStatus = {
  app: {
    name?: string
    version: string
    commit: string
    built_at?: string
    environment: string
    uptime_seconds: number
  }
  database: {
    ready: boolean
    latency_ms: number
    migrations: {
      applied: number
      pending: number
      latest: string
    }
    schema_ready: boolean
  }
  storage: {
    path: string
    writable: boolean
    // 存储用量（后端 A 线契约）：私有卷上资产与附件的字节数合计、软配额与占比。
    // 软配额只是提示阈值，超限只做只读警告，不会阻断上传。
    // 旧版 API 不返回这些字段时，展示层按 0/未设配额处理。
    used_bytes: number
    asset_bytes: number
    attachment_bytes: number
    soft_limit_bytes: number
    usage_ratio: number
    over_soft_limit: boolean
    // 后端聚合 SUM 超时或失败时会带上这个标记，字节数此时为 0（不代表真的空）。
    storage_error?: string
  }
  migrations_error?: string
}
