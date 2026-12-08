export type UpdatePolicy = 'LIFETIME' | 'TILL_DATE' | 'CURRENT_ONLY'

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
  // 商品资料 v2：旧版 API 不返回这些字段，前端按可选处理并回退默认值。
  highlights?: string[]
  license_terms?: string
  requirements?: string
  support_period?: string
  update_policy?: UpdatePolicy
  update_until?: string | null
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
}

/** 权益可见的新版本（GET /api/v1/delivery 的 updates，按发布时间倒序）。 */
export type DeliveryUpdate = {
  release_id: string
  version: string
  changelog: string
  published_at: string
}

export type Delivery = {
  entitlement_id: string
  valid_until: string
  max_downloads?: number
  downloads_used?: number
  base_release_id?: string
  base_version?: string
  update_policy?: UpdatePolicy
  update_until?: string | null
  product: Product
  assets: Asset[]
  // v0.6.0 起交付接口总会返回该数组（没有更新时为空数组）；旧后端不返回时按空处理。
  updates?: DeliveryUpdate[]
}

/** 一次下载的追踪记录（GET /api/v1/delivery/downloads）。 */
export type DownloadRecord = {
  id: string
  marker: string
  file_name: string
  release_version: string
  result: string
  created_at: string
}

export type DownloadHistory = { items: DownloadRecord[]; total: number }

export type ProductList = { items: Product[]; space_name?: string }
export type RedeemResponse = { access_token: string; product_id: string }
export type DownloadTicket = { url: string; expires_at: string }

/** 兑换码状态查询（POST /api/v1/redeem/lookup）的可见状态。 */
export type RedeemLookupStatus = 'ASSIGNED' | 'ACTIVE' | 'SUSPENDED' | 'REVOKED' | 'REFUNDED' | 'EXPIRED'

/**
 * 买家自查的兑换码状态。只有 ACTIVE 会带 access_token：后端会重新签发门票，
 * 因此旧链接在查询成功那一刻失效，页面必须把这一点讲清楚。
 * 其余状态只返回状态、商品名与 hint 文案键，不含订单号或租户信息。
 */
export type RedeemLookup = {
  status: RedeemLookupStatus
  product_name: string
  /** ASSIGNED：兑换码本身的有效期（未兑换前）。 */
  code_ttl_until?: string
  access_days?: number
  max_downloads?: number
  /** ACTIVE：重新签发的交付门票。 */
  access_token?: string
  valid_until?: string
  downloads_used?: number
  /** 失效原因文案键，前端映射为中文提示。 */
  hint?: string
}

/** 公开目录排序（v0.7.0）：latest 按发布时间倒序，name 按名称升序。 */
export type ProductSort = 'latest' | 'name'

/** 公开目录筛选参数（v0.7.0）：与后端 q / sort / update_policy 一一对应。 */
export type ProductFilter = {
  /** 1–60 字符，匹配名称与短描述；空字符串表示不过滤。 */
  q?: string
  sort?: ProductSort
  updatePolicy?: UpdatePolicy
}

// 公开构建元数据（GET /api/v1/meta）。页脚只消费 version，其余字段用于诊断。
export type Meta = {
  name: string
  version: string
  commit: string
  built_at: string
  environment: string
  schema_version?: string
}
