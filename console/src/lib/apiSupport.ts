import { z } from 'zod'
import { ApiError, request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 运营端售后工单 API。类型与标签写在本模块内，避免与 console/src/types.ts
// 的并行写入冲突；端点前缀复用 OPERATOR_API_PATH，不硬编码 cp-7f3c。
//
// 契约：
//   GET   /support/tickets?status=&limit=&offset=  → {items,total,limit,offset,has_more,counts}
//   GET   /support/tickets/{id}                    → {ticket,messages,attachments}
//   POST  /support/tickets/{id}/messages           → 201 {message,ticket}
//   POST  /support/tickets/{id}/attachments        → 201 {attachment}
//   GET   /support/attachments/{id}                → 文件流（support.read）
//   PATCH /support/tickets/{id}                    → 200 {ticket}

export type SupportCategory = 'DOWNLOAD' | 'LICENSE' | 'REFUND' | 'OTHER'
export type SupportStatus = 'OPEN' | 'PENDING' | 'RESOLVED' | 'CLOSED'
export type SupportPriority = 'LOW' | 'NORMAL' | 'HIGH'
export type SupportAuthorKind = 'BUYER' | 'OPERATOR'

export type SupportAttachment = {
  id: string
  ticket_id?: string
  message_id?: string
  file_name: string
  content_type: string
  size_bytes: number
  author_kind: SupportAuthorKind
  created_at: string
}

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
  first_response_due: string
  resolve_due: string
  first_responded_at: string | null
}

export type SupportMessage = {
  id: string
  author_kind: SupportAuthorKind
  author_label: string
  body: string
  created_at: string
  attachments: SupportAttachment[]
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

export type SupportTicketThread = { ticket: SupportTicket; messages: SupportMessage[]; attachments: SupportAttachment[] }
export type SupportMessageCreated = { message: SupportMessage; ticket: SupportTicket }
export type SupportAttachmentCreated = { attachment: SupportAttachment }
export type SupportTicketQuery = { status?: SupportStatus | 'ALL'; limit?: number; offset?: number }
export type SupportTicketPatch = { status?: SupportStatus; priority?: SupportPriority }

/** 附件限制与后端一致：10 MiB、单工单 10 个、类型白名单。 */
export const SUPPORT_ATTACHMENT_MAX_BYTES = 10 * 1024 * 1024
export const SUPPORT_ATTACHMENT_MAX_PER_TICKET = 10
export const SUPPORT_ATTACHMENT_ACCEPT = '.png,.jpg,.jpeg,.pdf,.txt,.zip'

const ATTACHMENT_TYPE_BY_EXTENSION: Record<string, string> = {
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  pdf: 'application/pdf',
  txt: 'text/plain',
  zip: 'application/zip',
}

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
const attachmentIDSchema = z.string().trim().min(1).max(64)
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

function operatorAPIURL(path: string) {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  return configured ? `${configured}${path}` : path
}

/** 前端预校验：类型按扩展名（与后端一致），再检查空文件与 10 MiB 上限。 */
export function validateSupportAttachment(file: File): string {
  const name = file.name.toLowerCase()
  const extension = name.slice(name.lastIndexOf('.') + 1)
  if (!(extension in ATTACHMENT_TYPE_BY_EXTENSION)) return '只能上传 PNG、JPEG、PDF、TXT 或 ZIP 文件。'
  if (file.size <= 0) return '这个文件是空的，请换一个再试。'
  if (file.size > SUPPORT_ATTACHMENT_MAX_BYTES) return '附件不能超过 10 MiB，请压缩或截取关键部分。'
  return ''
}

export function formatSupportAttachmentSize(sizeBytes: number): string {
  if (!Number.isFinite(sizeBytes) || sizeBytes <= 0) return '0 B'
  if (sizeBytes < 1024) return `${sizeBytes} B`
  if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(1)} KiB`
  return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MiB`
}

/** true 表示截止时间已经过去；空值或非法时间一律按「未逾期」处理。 */
export function isSupportDeadlineOverdue(value: string | null | undefined, now: Date = new Date()): boolean {
  if (!value) return false
  const deadline = new Date(value)
  if (Number.isNaN(deadline.getTime())) return false
  return deadline.getTime() < now.getTime()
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

/** 运营上传附件：需要 support.manage，multipart 字段 file。 */
export function uploadSupportAttachment(token: string, ticketID: string, file: File) {
  const id = ticketIDSchema.parse(ticketID)
  const validation = validateSupportAttachment(file)
  if (validation) return Promise.reject(new ApiError(validation, 'invalid_attachment', 400))
  const body = new FormData()
  body.append('file', file)
  return request<SupportAttachmentCreated>(operatorSupportEndpoint(`/tickets/${encodeURIComponent(id)}/attachments`), {
    method: 'POST',
    headers: withBearer(token),
    body,
  })
}

/** 下载附件：走带 Authorization 的 fetch + blob，不生成长期 URL。 */
export async function fetchSupportAttachmentBlob(token: string, attachmentID: string): Promise<Blob> {
  const id = attachmentIDSchema.parse(attachmentID)
  let response: Response
  try {
    response = await fetch(operatorAPIURL(operatorSupportEndpoint(`/attachments/${encodeURIComponent(id)}`)), {
      headers: withBearer(token),
    })
  } catch {
    throw new ApiError('网络连接异常，请检查网络后重试。', 'network_error', 0)
  }
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}))
    throw new ApiError(payload.message ?? '附件暂时无法下载。', payload.code ?? 'attachment_download_failed', response.status)
  }
  return response.blob()
}

export async function saveSupportAttachment(token: string, attachment: SupportAttachment): Promise<void> {
  const blob = await fetchSupportAttachmentBlob(token, attachment.id)
  const objectURL = URL.createObjectURL(blob)
  try {
    const anchor = document.createElement('a')
    anchor.href = objectURL
    anchor.download = attachment.file_name
    anchor.rel = 'noopener'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    URL.revokeObjectURL(objectURL)
  }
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
