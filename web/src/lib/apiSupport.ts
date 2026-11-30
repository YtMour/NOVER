import { z } from 'zod'
import { ApiError, request, withBearer } from './api'

// 售后工单 API（买家侧）。类型与文案标签写在本模块内，避免与共享
// types.ts 的并行写入冲突；请求复用 ./api 的 request / withBearer 与
// ApiError 错误契约（后端统一返回 {code,message}）。
//
// 契约：
//   POST /api/v1/support/tickets              → 201 {ticket}
//   GET  /api/v1/support/tickets              → {items: ticket[]}
//   GET  /api/v1/support/tickets/{id}         → {ticket, messages, attachments}
//   POST /api/v1/support/tickets/{id}/messages → 201 {message, ticket}
//   POST /api/v1/support/tickets/{id}/attachments → 201 {attachment}
//   GET  /api/v1/support/attachments/{id}     → 文件流（Bearer，不走 URL）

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

export type SupportTicketList = { items: SupportTicket[] }
export type SupportTicketThread = { ticket: SupportTicket; messages: SupportMessage[]; attachments: SupportAttachment[] }
export type SupportTicketCreated = { ticket: SupportTicket }
export type SupportMessageCreated = { message: SupportMessage; ticket: SupportTicket }
export type SupportAttachmentCreated = { attachment: SupportAttachment }

export type SupportTicketInput = {
  category: SupportCategory
  subject: string
  message: string
}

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
const attachmentIDSchema = z.string().trim().min(1).max(64)
const ticketInputSchema = z.object({
  category: categorySchema,
  subject: subjectSchema,
  message: bodySchema,
})

function supportAPIURL(path: string) {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  return configured ? `${configured}${path}` : path
}

/**
 * 前端预校验附件：类型按扩展名判断（与后端一致），再检查空文件与 10 MiB 上限。
 * 返回空字符串表示通过；返回文案用于展示，后端仍会独立校验。
 */
export function validateSupportAttachment(file: File): string {
  const name = file.name.toLowerCase()
  const extension = name.slice(name.lastIndexOf('.') + 1)
  if (!(extension in ATTACHMENT_TYPE_BY_EXTENSION)) return '只能上传 PNG、JPEG、PDF、TXT 或 ZIP 文件。'
  if (file.size <= 0) return '这个文件是空的，请换一个再试。'
  if (file.size > SUPPORT_ATTACHMENT_MAX_BYTES) return '附件不能超过 10 MiB，请压缩或截取关键部分。'
  return ''
}

/** 字节数转可读文案，仅用于附件列表展示。 */
export function formatSupportAttachmentSize(sizeBytes: number): string {
  if (!Number.isFinite(sizeBytes) || sizeBytes <= 0) return '0 B'
  if (sizeBytes < 1024) return `${sizeBytes} B`
  if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(1)} KiB`
  return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MiB`
}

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

/** 上传单个附件（multipart 字段 file）；成功返回 201 {attachment}。 */
export function uploadSupportAttachment(token: string, ticketID: string, file: File) {
  const id = ticketIDSchema.parse(ticketID)
  const validation = validateSupportAttachment(file)
  if (validation) return Promise.reject(new ApiError(validation, 'invalid_attachment', 400))
  const body = new FormData()
  body.append('file', file)
  return request<SupportAttachmentCreated>(`/api/v1/support/tickets/${encodeURIComponent(id)}/attachments`, {
    method: 'POST',
    headers: withBearer(token),
    body,
  })
}

/**
 * 下载附件：附件接口只认 Authorization，所以这里必须 fetch + blob，
 * 不能把 access_token 拼进 URL（URL 会进历史记录与日志）。
 */
export async function fetchSupportAttachmentBlob(token: string, attachmentID: string): Promise<Blob> {
  const id = attachmentIDSchema.parse(attachmentID)
  let response: Response
  try {
    response = await fetch(supportAPIURL(`/api/v1/support/attachments/${encodeURIComponent(id)}`), {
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

/** 取回附件 blob 后交给浏览器保存，文件名沿用服务端记录的原始名称。 */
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
