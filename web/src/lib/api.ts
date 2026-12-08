import { z } from 'zod'
import type { Delivery, DownloadTicket, Meta, Product, ProductFilter, ProductList, RedeemLookup, RedeemResponse } from '../types'

export class ApiError extends Error {
  constructor(message: string, readonly code: string, readonly status: number, readonly retryAfter?: number) {
    super(message)
    this.name = 'ApiError'
  }
}

const NETWORK_ERROR_MESSAGE = '网络连接异常，请检查网络后重试。'

function parseRetryAfter(response: Response): number | undefined {
  if (response.status !== 429) return undefined
  const header = response.headers.get('Retry-After')
  if (!header) return undefined
  const seconds = Number(header.trim())
  if (!Number.isFinite(seconds) || seconds < 0) return undefined
  return Math.ceil(seconds)
}

function rateLimitMessage(message: string, retryAfter?: number) {
  return retryAfter === undefined ? `${message} 请稍后重试。` : `${message} 请 ${retryAfter} 秒后重试。`
}

function apiURL(path: string) {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  if (configured) return `${configured}${path}`
  // The Vite/Nginx proxy keeps localhost, 127.0.0.1 and custom domains on
  // the same origin; an explicit base URL remains available for split deploys.
  return path
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response
  try {
    response = await fetch(apiURL(path), init)
  } catch {
    throw new ApiError(NETWORK_ERROR_MESSAGE, 'network_error', 0)
  }
  const payload = await response.json().catch(() => ({}))
  if (!response.ok) {
    const retryAfter = parseRetryAfter(response)
    const message = payload.message ?? '请求暂时没有完成。'
    throw new ApiError(
      response.status === 429 ? rateLimitMessage(message, retryAfter) : message,
      payload.code ?? 'request_failed',
      response.status,
      retryAfter,
    )
  }
  return payload as T
}

export function withBearer(token: string): HeadersInit {
  return { Authorization: `Bearer ${token}` }
}

export function loadServiceHealth() {
  return request<{ status: 'ready' }>('/readyz')
}

/** 公开版本元数据；页脚据此显示当前部署版本，接口失败时静默隐藏。 */
export function loadMeta() {
  return request<Meta>('/api/v1/meta')
}

/**
 * 公开目录筛选参数（v0.7.0）。q 上限与后端一致为 60 字符，排序与更新策略走白名单，
 * 这样前端永远不会把明显非法的参数送到服务端。
 */
const productFilterSchema = z.object({
  q: z.string().trim().max(60).optional(),
  sort: z.enum(['latest', 'name']).optional(),
  updatePolicy: z.enum(['LIFETIME', 'TILL_DATE', 'CURRENT_ONLY']).optional(),
})

/** 商品目录查询：space 为空时用默认租户的公开目录。 */
export type ProductQuery = ProductFilter & { space?: string }

/** 公开商品目录（GET /api/v1/products 或 GET /api/v1/spaces/{slug}/products）。 */
export function fetchProducts({ space, q, sort, updatePolicy }: ProductQuery = {}) {
  const params = new URLSearchParams()
  const parsed = productFilterSchema.parse({ q, sort, updatePolicy })
  if (parsed.q) params.set('q', parsed.q)
  if (parsed.sort) params.set('sort', parsed.sort)
  if (parsed.updatePolicy) params.set('update_policy', parsed.updatePolicy)
  const query = params.toString()
  const path = space ? `/api/v1/spaces/${encodeURIComponent(space)}/products` : '/api/v1/products'
  return request<ProductList>(query ? `${path}?${query}` : path)
}

/** 兼容旧调用点：只传空间时等价于未筛选的目录。 */
export function loadPublicProducts(spaceSlug?: string, filter?: ProductFilter) {
  return fetchProducts({ ...filter, space: spaceSlug })
}

/** 公开商品详情：不存在或已下架时后端返回 404 product_not_found。 */
export function loadProductDetail(productID: string, spaceSlug?: string) {
  const productPath = `/products/${encodeURIComponent(productID)}`
  return request<Product>(spaceSlug ? `/api/v1/spaces/${encodeURIComponent(spaceSlug)}${productPath}` : `/api/v1${productPath}`)
}

export function submitJoinApplication(input: { organization_name: string; contact_name: string; email: string; desired_username: string; expected_password: string; use_case: string }) {
  const payload = z.object({
    organization_name: z.string().trim().min(2).max(120),
    contact_name: z.string().trim().min(2).max(80),
    email: z.string().trim().email().max(254),
    desired_username: z.string().trim().toLowerCase().regex(/^[a-z][a-z0-9_-]{3,31}$/),
    expected_password: z.string().min(8).max(200),
    use_case: z.string().trim().min(10).max(1200),
  }).parse(input)
  return request<{ id: string; status: 'PENDING'; created_at: string }>('/api/v1/join-applications', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload),
  })
}

/**
 * 把买家输入的任意写法收敛成后端接受的规范码：大写、去分隔符、补 NVR- 前缀。
 * 兑换与状态查询共用，避免两个入口对同一串字符给出不同的判断。
 */
function canonicalRedeemCode(code: string) {
  const normalized = code.trim().toUpperCase().replaceAll('-', '').replace(/^NVR/, '')
  if (!/^[A-Z2-7]{26}$/.test(normalized)) throw new ApiError('兑换码格式不正确，请核对字符后重试。', 'invalid_code_format', 400)
  const groups = normalized.match(/.{1,4}/g) ?? []
  return z.object({ code: z.string().trim().min(1).max(40) }).parse({ code: `NVR-${groups.join('-')}` })
}

export async function redeemCode(code: string) {
  return request<RedeemResponse>('/api/v1/redeem', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(canonicalRedeemCode(code)),
  })
}

/**
 * 兑换码状态查询（POST /api/v1/redeem/lookup）。
 *
 * 只凭兑换码本身查询，不需要交付 token。ACTIVE 会重新签发一张门票：旧链接
 * 从这一刻起失效，所以调用方必须把新 token 写入 sessionStorage 并提示买家。
 * 未找到返回 404 code_not_found，与兑换接口一致。
 */
export async function lookupRedeemCode(code: string) {
  return request<RedeemLookup>('/api/v1/redeem/lookup', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(canonicalRedeemCode(code)),
  })
}

export function loadDelivery(token: string) {
  return request<Delivery>('/api/v1/delivery', { headers: withBearer(token) })
}

export function createDownloadTicket(token: string, assetId: string) {
  return request<DownloadTicket>(`/api/v1/assets/${assetId}/ticket`, { method: 'POST', headers: withBearer(token) })
}
