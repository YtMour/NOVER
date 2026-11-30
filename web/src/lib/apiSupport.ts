import { z } from 'zod'
import { request, withBearer } from './api'

// 售后工单 API（买家侧）。类型与文案标签写在本模块内，避免与共享
// types.ts 的并行写入冲突；请求复用 ./api 的 request / withBearer 与
// ApiError 错误契约（后端统一返回 {code,message}）。
//
// 契约：
//   POST /api/v1/support/tickets              → 201 {ticket}
//   GET  /api/v1/support/tickets              → {items: ticket[]}
//   GET  /api/v1/support/tickets/{id}         → {ticket, messages}
//   POST /api/v1/support/tickets/{id}/messages → 201 {message, ticket}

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

export type SupportTicketList = { items: SupportTicket[] }
export type SupportTicketThread = { ticket: SupportTicket; messages: SupportMessage[] }
export type SupportTicketCreated = { ticket: SupportTicket }
export type SupportMessageCreated = { message: SupportMessage; ticket: SupportTicket }

export type SupportTicketInput = {
  category: SupportCategory
  subject: string
  message: string
}

/** 类别在下拉里直接显示业务词，避免买家看到英文枚举值。 */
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

const categorySchema = z.enum(['DOWNLOAD', 'LICENSE', 'REFUND', 'OTHER'])
const subjectSchema = z.string().trim().min(1).max(120)
const bodySchema = z.string().trim().min(1).max(4000)
const ticketIDSchema = z.string().trim().min(1).max(64)
const ticketInputSchema = z.object({
  category: categorySchema,
  subject: subjectSchema,
  message: bodySchema,
})

/** 当前 access_token 对应权益的工单列表，按最后消息时间倒序，最多 20 条。 */
export function listSupportTickets(token: string) {
  return request<SupportTicketList>('/api/v1/support/tickets', { headers: withBearer(token) })
}

/** 单个工单的详情与完整消息时间线；跨权益/跨租户一律 404 ticket_not_found。 */
export function loadSupportTicketThread(token: string, ticketID: string) {
  const id = ticketIDSchema.parse(ticketID)
  return request<SupportTicketThread>(`/api/v1/support/tickets/${encodeURIComponent(id)}`, { headers: withBearer(token) })
}

/** 新建工单：category 枚举固定，subject 1-120 字，message 1-4000 字。 */
export function createSupportTicket(token: string, input: SupportTicketInput) {
  const payload = ticketInputSchema.parse(input)
  return request<SupportTicketCreated>('/api/v1/support/tickets', {
    method: 'POST',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}

/** 买家回复；已解决工单会被后端重新打开，已关闭工单返回 409 ticket_closed。 */
export function replySupportTicket(token: string, ticketID: string, message: string) {
  const id = ticketIDSchema.parse(ticketID)
  const payload = z.object({ message: bodySchema }).parse({ message })
  return request<SupportMessageCreated>(`/api/v1/support/tickets/${encodeURIComponent(id)}/messages`, {
    method: 'POST',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
}
