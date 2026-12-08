import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 运营健康 + 存储观测（v0.11.0）。一个请求同时拿到计数与存储用量，顶部健康条
// 因此不需要再打 /system/status；存储字段缺失时退化为 0/false，旧 API 也能解析。
// 软配额只观测、不阻断上传，前端只做提示。
const opsHealthSnapshotSchema = z.object({
  generated_at: z.string(),
  failed_webhooks: z.number(),
  dead_webhooks: z.number(),
  pending_webhooks: z.number(),
  failed_exports: z.number(),
  active_exports: z.number(),
  open_tickets: z.number(),
  overdue_tickets: z.number(),
  unresponded_first: z.number(),
  storage_used_bytes: z.number().nonnegative().default(0),
  storage_soft_limit_bytes: z.number().nonnegative().default(0),
  storage_usage_ratio: z.number().min(0).max(1).default(0),
  storage_over_soft_limit: z.boolean().default(false),
  storage_error: z.boolean().default(false),
})

export type OpsHealthSnapshot = z.infer<typeof opsHealthSnapshotSchema>

export type OpsHealthStorage = {
  usedBytes: number
  softLimitBytes: number
  usageRatio: number
  overSoftLimit: boolean
  unreadable: boolean
}

export function loadOpsHealthSnapshot(token: string): Promise<OpsHealthSnapshot> {
  return request<unknown>(`/api/v1/${OPERATOR_API_PATH}/ops/health`, { headers: withBearer(token) })
    .then((payload) => opsHealthSnapshotSchema.parse(payload))
}

// storageHealth 归一化存储字段：比例夹在 0-1，未配置配额（0）时一律不告警。
export function storageHealth(health: OpsHealthSnapshot): OpsHealthStorage {
  return {
    usedBytes: health.storage_used_bytes,
    softLimitBytes: health.storage_soft_limit_bytes,
    usageRatio: Math.min(Math.max(health.storage_usage_ratio, 0), 1),
    overSoftLimit: health.storage_over_soft_limit && health.storage_soft_limit_bytes > 0,
    unreadable: health.storage_error,
  }
}

// storageWarning 只在真正超软配额时返回文案（已用/配额百分比），否则返回 null：
// 健康条据此决定是否占用警示位，读不到用量时由调用方显示中性提示。
export function storageWarning(health: OpsHealthSnapshot): string | null {
  const storage = storageHealth(health)
  if (storage.unreadable || !storage.overSoftLimit) return null
  const percent = Math.round(storage.usageRatio * 100)
  return `存储超配额 ${percent}%（${formatBytes(storage.usedBytes)} / ${formatBytes(storage.softLimitBytes)}）`
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  const digits = unit === 0 || value >= 100 ? 0 : 1
  return `${value.toFixed(digits)} ${units[unit]}`
}
