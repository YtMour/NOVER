import { z } from 'zod'
import { ApiError } from './api'
import { OPERATOR_API_PATH } from './routes'

// 控制台审计导出 API（v0.8.0 B 线）。只负责一件事：带运营会话请求
// /audit-events/export，拿到 Blob、文件名与格式，由调用方触发下载。
// 端点契约：format=csv|json（默认 csv）、limit 1-5000（默认 1000）、
// from/to 为 RFC3339；租户来自会话，前端不传租户参数。

export type AuditExportFormat = 'csv' | 'json'

export type AuditExportQuery = {
  format?: AuditExportFormat
  from?: string
  to?: string
  limit?: number
}

export type AuditExportDownload = {
  blob: Blob
  fileName: string
  contentType: string
  format: AuditExportFormat
}

const querySchema = z.object({
  format: z.enum(['csv', 'json']),
  from: z.string().trim().max(64),
  to: z.string().trim().max(64),
  limit: z.number().int().min(1).max(5000),
})

function auditExportURL(query: AuditExportQuery = {}) {
  const input = querySchema.parse({
    format: query.format ?? 'csv',
    from: query.from ?? '',
    to: query.to ?? '',
    limit: query.limit ?? 1000,
  })
  const params = new URLSearchParams({ format: input.format, limit: String(input.limit) })
  if (input.from) params.set('from', input.from)
  if (input.to) params.set('to', input.to)
  return `/api/v1/${OPERATOR_API_PATH}/audit-events/export?${params.toString()}`
}

function apiBase() {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  return configured ?? ''
}

/**
 * 文件名优先取后端 Content-Disposition，其次按格式与当天日期兜底，
 * 保证下载链接一定带扩展名（CSV 可直接被表格软件识别）。
 */
export function auditExportFileName(contentDisposition: string | null, format: AuditExportFormat) {
  const match = contentDisposition?.match(/filename="([^"]+)"/)
  if (match?.[1]) return match[1]
  const today = new Date().toISOString().slice(0, 10).replace(/-/g, '')
  return `audit-events-${today}.${format}`
}

/** 请求导出并返回 Blob；400 等错误按项目约定读取 code/message。 */
export async function downloadAuditExport(token: string, query: AuditExportQuery = {}): Promise<AuditExportDownload> {
  const format = query.format ?? 'csv'
  const path = auditExportURL(query)
  let response: Response
  try {
    response = await fetch(apiBase() + path, { headers: { Authorization: `Bearer ${token}` } })
  } catch {
    throw new ApiError('网络连接异常，请检查网络后重试。', 'network_error', 0)
  }
  if (!response.ok) {
    const payload = (await response.json().catch(() => ({}))) as { code?: string; message?: string }
    throw new ApiError(payload.message ?? '审计导出没有完成，请稍后重试。', payload.code ?? 'request_failed', response.status)
  }
  return {
    blob: await response.blob(),
    fileName: auditExportFileName(response.headers.get('Content-Disposition'), format),
    contentType: response.headers.get('Content-Type') ?? '',
    format,
  }
}

/** 用临时 object URL 触发浏览器下载，不写入任何持久状态。 */
export function saveAuditExport(download: AuditExportDownload) {
  const objectURL = URL.createObjectURL(download.blob)
  const link = document.createElement('a')
  link.href = objectURL
  link.download = download.fileName
  link.rel = 'noopener'
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(objectURL)
}
