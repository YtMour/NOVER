import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 运营端售后工单 API。类型与标签写在本模块内，避免与 console/src/types.ts
// 的并行写入冲突；端点前缀复用 OPERATOR_API_PATH，不硬编码 cp-7f3c。
//
// 契约：
//   GET   /support/tickets?status=&limit=&offset=  → {items,total,limit,offset,has_more,counts}
//   GET   /support/tickets/{id}                    → {ticket,messages}
//   POST  /support/tickets/{id}/messages           → 201 {message,ticket}
//   PATCH /support/tickets/{id}                    → 200 {ticket}

export type SupportCategory = 'DOWNLOAD' | 'LICENSE' | 'REFUND' | 'OTHER'
export type SupportStatus = 'OPEN' | 'PENDING' | 'RESOLVED' | 'CLOSED'
export type SupportPriority = 'LOW' | 'NORMAL' | 'HIGH'
export type SupportAuthorKind = 'BUYER' | 'OPERATOR'

export type SupportTicket = {
  id: string
  product_id: string
  product_name: string
  entitlement_id: string
  category: SupportCategory
  subject: string
  status: SupportStatus
  priority: SupportPriority
  buyer_label: string
  message_count: number
  last_message_preview: string
  last_message_at: string
  created_at: string
  updated_at: string
}

export type SupportMessage = {
  id: string
  author_kind: SupportAuthorKind
  author_label: string
  body: string
  created_at: string
}

export type SupportTicketCounts = Record<SupportStatus, number>

export type SupportTicketPage = {
  items: SupportTicket[]
  total: number
  limit: number
  offset: number
  has_more: boolean
  counts: SupportTicketCounts
}

export type SupportTicketThread = { ticket: SupportTicket; messages: SupportMessage[] }
export type SupportMessageCreated = { message: SupportMessage; ticket: SupportTicket }
export type SupportTicketQuery = { status?: SupportStatus | 'ALL'; limit?: number; offset?: number }
export type SupportTicketPatch = { status?: SupportStatus; priority?: SupportPriority }

export const SUPPORT_CATEGORY_LABELS: Record<SupportCategory, string> = {
  DOWNLOAD: '下载与文件',
  LICENSE: '授权与激活',
  REFUND: '退款与售后',
  OTHER: '其他问题',
}

export const SUPPORT_STATUS_LABELS: Record<SupportStatus, string> = {
  OPEN: '待处理',
  PENDING: '处理中',
  RESOLVED: '已解决',
  CLOSED: '已关闭',
}

export const SUPPORT_PRIORITY_LABELS: Record<SupportPriority, string> = {
  LOW: '低',
  NORMAL: '普通',
  HIGH: '高',
}

export const SUPPORT_STATUS_ORDER: SupportStatus[] = ['OPEN', 'PENDING', 'RESOLVED', 'CLOSED']

const statusSchema = z.enum(['OPEN', 'PENDING', 'RESOLVED', 'CLOSED'])
const prioritySchema = z.enum(['LOW', 'NORMAL', 'HIGH'])
const ticketIDSchema = z.string().trim().min(1).max(64)
const messageBodySchema = z.string().trim().min(1).max(4000)
const ticketQuerySchema = z.object({
  status: statusSchema.nullable(),
  limit: z.number().int().min(1).max(100),
  offset: z.number().int().min(0),
})
const ticketPatchSchema = z.object({
  status: statusSchema.optional(),
  priority: prioritySchema.optional(),
}).refine((value) => value.status !== undefined || value.priority !== undefined, '至少要修改状态或优先级中的一项')

function operatorSupportEndpoint(path: string) {
  return `/api/v1/${OPERATOR_API_PATH}/support${path}`
}

/** 租户工单分页列表；status 传 'ALL' 或不传表示全部，counts 只受租户过滤。 */
export function loadSupportTickets(token: string, query: SupportTicketQuery = {}) {
  const rawStatus = query.status ?? 'ALL'
  const input = ticketQuerySchema.parse({
    status: rawStatus === 'ALL' ? null : rawStatus,
    limit: query.limit ?? 20,
    offset: query.offset ?? 0,
  })
  const params = new URLSearchParams({ limit: String(input.limit), offset: String(input.offset) })
  if (input.status) params.set('status', input.status)
  return request<SupportTicketPage>(operatorSupportEndpoint(`/tickets?${params.toString()}`), { headers: withBearer(token) })
}

/** 单个工单详情与完整消息时间线；跨租户一律 404 ticket_not_found。 */
export function loadSupportTicketThread(token: string, ticketID: string) {
  const id = ticketIDSchema.parse(ticketID)
  return request<SupportTicketThread>(operatorSupportEndpoint(`/tickets/${encodeURIComponent(id)}`), { headers: withBearer(token) })
}

/** 运营回复：需要 support.manage；后端会把 OPEN 工单推进到 PENDING。 */
export function replySupportTicket(token: string, ticketID: string, message: string) {
  const id = ticketIDSchema.parse(ticketID)
  const payload = z.object({ message: messageBodySchema }).parse({ message })
  return request<SupportMessageCreated>(operatorSupportEndpoint(`/tickets/${encodeURIComponent(id)}/messages`), {
    method: 'POST',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}

/** 改状态或优先级：两个字段都可选，但至少要有一项；空补丁在客户端直接拒绝。 */
export function updateSupportTicket(token: string, ticketID: string, patch: SupportTicketPatch) {
  const id = ticketIDSchema.parse(ticketID)
  const payload = ticketPatchSchema.parse(patch)
  return request<{ ticket: SupportTicket }>(operatorSupportEndpoint(`/tickets/${encodeURIComponent(id)}`), {
    method: 'PATCH',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}
