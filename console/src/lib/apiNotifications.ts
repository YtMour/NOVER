import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 运营站内通知中心 API（v0.7.0 B 线）。
// 类型与 zod 校验在本模块内自包含，避免改动 console/src/types.ts（由 Lead 汇总）。
// 通知由 0009 迁移里的数据库触发器产生，前端只负责读列表与写已读状态。

export type NotificationKind = 'TICKET_CREATED' | 'TICKET_REPLIED' | 'REFUND_APPLIED' | 'DOWNLOAD_FAILED'

export type OperatorNotification = {
  id: string
  kind: NotificationKind
  title: string
  body: string
  resource_type: string
  resource_id: string
  read_at: string | null
  created_at: string
}

export type NotificationList = {
  items: OperatorNotification[]
  total: number
  unread: number
  limit: number
  offset: number
  has_more: boolean
}

export type NotificationListQuery = {
  unreadOnly?: boolean
  limit?: number
  offset?: number
}

export type NotificationMarkReadInput = {
  /** 指定要标记已读的通知 id；为空或缺省时按后端约定标记全部未读。 */
  ids?: string[]
  /** true 表示把当前租户所有未读通知标记为已读。 */
  all?: boolean
}

export const NOTIFICATION_DEFAULT_LIMIT = 20
export const NOTIFICATION_MAX_LIMIT = 50
const NOTIFICATION_MAX_IDS = 200
const NOTIFICATION_ID_MAX_LEN = 128

const listQuerySchema = z.object({
  unreadOnly: z.boolean(),
  limit: z.number().int().min(1).max(NOTIFICATION_MAX_LIMIT),
  offset: z.number().int().min(0),
})

function operatorEndpoint(path: string) {
  return `/api/v1/${OPERATOR_API_PATH}${path}`
}

/** 租户通知分页：默认 20 条、最多 50 条；unreadOnly 只把未读放进 items，unread 始终是租户未读数。 */
export function listNotifications(token: string, query: NotificationListQuery = {}) {
  const input = listQuerySchema.parse({
    unreadOnly: query.unreadOnly ?? false,
    limit: query.limit ?? NOTIFICATION_DEFAULT_LIMIT,
    offset: query.offset ?? 0,
  })
  const params = new URLSearchParams({ limit: String(input.limit), offset: String(input.offset) })
  if (input.unreadOnly) params.set('unread_only', 'true')
  return request<NotificationList>(`${operatorEndpoint('/notifications')}?${params.toString()}`, {
    headers: withBearer(token),
  })
}

const markReadSchema = z.object({
  ids: z.array(z.string().trim().min(1).max(NOTIFICATION_ID_MAX_LEN)).max(NOTIFICATION_MAX_IDS).optional(),
  all: z.boolean(),
})

/**
 * 标记通知已读。与后端一致：all=true 或 ids 为空都表示「全部已读」，
 * 否则只更新给定的 id（去重后最多 200 个）。返回剩余的租户未读数。
 */
export function markNotificationsRead(token: string, input: NotificationMarkReadInput = {}) {
  const parsed = markReadSchema.parse({
    ids: input.ids?.map((id) => id.trim()).filter(Boolean),
    all: input.all ?? false,
  })
  const uniqueIds = parsed.ids ? Array.from(new Set(parsed.ids)).slice(0, NOTIFICATION_MAX_IDS) : []
  const payload = parsed.all || uniqueIds.length === 0 ? { all: true } : { ids: uniqueIds }
  return request<{ unread: number }>(operatorEndpoint('/notifications/read'), {
    method: 'POST',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}
