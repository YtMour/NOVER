import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 商户运营分析（GET /api/v1/{operator API}/analytics?days=7|30|90，activity.read）。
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

// CSV 导出：只做序列化，不碰 DOM，方便复用与测试。
// 行结构固定为 section + date/product_id/name + redemptions/downloads/refunds/active_entitlements，
// 这样逐日明细、窗口汇总和 Top 商品能共用一套表头，Excel/Numbers 打开即可读。
function csvCell(value: string | number) {
  const text = String(value)
  return /[",\r\n]/.test(text) ? `"${text.replace(/"/g, '""')}"` : text
}

export function buildAnalyticsCSV(analytics: MerchantAnalytics): string {
  const { totals, daily, top_products: topProducts } = analytics
  const rows: (string | number)[][] = [
    ['section', 'date', 'product_id', 'name', 'redemptions', 'downloads', 'refunds', 'active_entitlements'],
    ...daily.map((point) => ['daily', point.date, '', '', point.redemptions, point.downloads, '', '']),
    ['totals', '', '', '', totals.redemptions, totals.downloads, totals.refunds, totals.active_entitlements],
    ...topProducts.map((item) => ['top_product', '', item.product_id, item.name, item.redemptions, item.downloads, '', '']),
  ]
  // UTF-8 BOM：让 Excel 直接按 UTF-8 打开，中文商品名不乱码。
  return `\uFEFF${rows.map((row) => row.map(csvCell).join(',')).join('\r\n')}\r\n`
}

export function analyticsCSVFilename(analytics: MerchantAnalytics): string {
  // 文件名带窗口天数与本地导出日期，方便同一天的多次导出区分。
  const now = new Date()
  const stamp = `${now.getFullYear()}${String(now.getMonth() + 1).padStart(2, '0')}${String(now.getDate()).padStart(2, '0')}`
  return `nover-analytics-${analytics.window_days}d-${stamp}.csv`
}
