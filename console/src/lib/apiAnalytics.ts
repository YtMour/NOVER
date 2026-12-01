import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 商户运营分析（GET /api/v1/{operator API}/analytics?days=30，activity.read）。
// 一个请求拿到窗口总量、逐日兑换/下载与 Top 商品；租户由运营会话决定。
// 控制台只做展示：口径与聚合都在后端，前端不再二次计算。
export type AnalyticsTotals = {
  redemptions: number
  downloads: number
  refunds: number
  active_entitlements: number
}

export type AnalyticsDailyPoint = {
  date: string
  redemptions: number
  downloads: number
}

export type AnalyticsTopProduct = {
  product_id: string
  name: string
  redemptions: number
  downloads: number
}

export type MerchantAnalytics = {
  window_days: number
  generated_at: string
  totals: AnalyticsTotals
  daily: AnalyticsDailyPoint[]
  top_products: AnalyticsTopProduct[]
  expiring_codes: number
  expiring_within_days: number
}

const analyticsSchema = z.object({
  window_days: z.number(),
  generated_at: z.string(),
  totals: z.object({
    redemptions: z.number(),
    downloads: z.number(),
    refunds: z.number(),
    active_entitlements: z.number(),
  }),
  daily: z.array(z.object({ date: z.string(), redemptions: z.number(), downloads: z.number() })),
  top_products: z.array(z.object({ product_id: z.string(), name: z.string(), redemptions: z.number(), downloads: z.number() })),
  expiring_codes: z.number(),
  expiring_within_days: z.number(),
})

// 后端只接受 7/30/90；这里用联合类型把非法窗口挡在编译期。
export type AnalyticsWindowDays = 7 | 30 | 90

export function loadMerchantAnalytics(token: string, days: AnalyticsWindowDays = 30): Promise<MerchantAnalytics> {
  return request<MerchantAnalytics>(`/api/v1/${OPERATOR_API_PATH}/analytics?days=${days}`, { headers: withBearer(token) }).then((payload) => analyticsSchema.parse(payload))
}
