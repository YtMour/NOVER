import { z } from 'zod'
import { ApiError, request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'
import { auditExportFileName, type AuditExportDownload, type AuditExportFormat } from './apiAuditExport'

// 控制台异步审计导出 API（v0.9.0 B 线）。
// 同步导出上限 5000 行；更大窗口走后台任务：POST 立即返回 202，
// 前端轮询 GET 状态，DONE 后用 download_url 拉取文件（24 小时过期）。
// 租户来自运营会话，前端不传 tenant 参数；错误按 code/message 约定处理。

export type AuditExportJobStatus = 'PENDING' | 'RUNNING' | 'DONE' | 'FAILED'

export type AuditExportJobResult = {
  rows: number
  size_bytes: number
  format: AuditExportFormat
  expires_at: string
  download_url?: string
}

export type AuditExportJob = {
  id: string
  status: AuditExportJobStatus
  attempts: number
  last_error: string | null
  result: AuditExportJobResult | null
  created_at: string
}

export type AuditExportJobList = {
  items: AuditExportJob[]
  limit: number
}

export type AuditExportJobCreateInput = {
  format: AuditExportFormat
  from?: string
  to?: string
}

export type AuditExportJobCreated = {
  id: string
  status: 'PENDING'
}

const createSchema = z.object({
  format: z.enum(['csv', 'json']),
  from: z.string().trim().max(64),
  to: z.string().trim().max(64),
})

function apiBase() {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  return configured ?? ''
}

/** 创建后台导出任务；body 只含 format 与可选 RFC3339 边界。 */
export function createAuditExportJob(token: string, input: AuditExportJobCreateInput): Promise<AuditExportJobCreated> {
  const parsed = createSchema.parse({ format: input.format, from: input.from ?? '', to: input.to ?? '' })
  const body: Record<string, string> = { format: parsed.format }
  if (parsed.from) body.from = parsed.from
  if (parsed.to) body.to = parsed.to
  return request<AuditExportJobCreated>(`/api/v1/${OPERATOR_API_PATH}/audit-exports`, {
    method: 'POST',
    headers: { ...withBearer(token), 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

/** 读取任务状态；DONE 且未过期时 result.download_url 非空。 */
export function loadAuditExportJob(token: string, jobId: string): Promise<AuditExportJob> {
  return request<AuditExportJob>(`/api/v1/${OPERATOR_API_PATH}/audit-exports/${encodeURIComponent(jobId)}`, {
    headers: withBearer(token),
  })
}

/** 用 download_url 拉取已生成的文件；过期/未完成时后端返回 404 export_not_found。 */
export async function downloadAuditExportJob(token: string, job: AuditExportJob): Promise<AuditExportDownload> {
  const url = job.result?.download_url
  const format: AuditExportFormat = job.result?.format ?? 'csv'
  if (!url) {
    throw new ApiError('导出文件尚未生成或已过期，请重新生成。', 'export_not_found', 404)
  }
  let response: Response
  try {
    response = await fetch(/^https?:/i.test(url) ? url : apiBase() + url, { headers: { Authorization: `Bearer ${token}` } })
  } catch {
    throw new ApiError('网络连接异常，请检查网络后重试。', 'network_error', 0)
  }
  if (!response.ok) {
    const payload = (await response.json().catch(() => ({}))) as { code?: string; message?: string }
    throw new ApiError(payload.message ?? '导出文件下载没有完成，请稍后重试。', payload.code ?? 'request_failed', response.status)
  }
  return {
    blob: await response.blob(),
    fileName: auditExportFileName(response.headers.get('Content-Disposition'), format),
    contentType: response.headers.get('Content-Type') ?? '',
    format,
  }
}

const jobSchema = z.object({
  id: z.string(),
  status: z.enum(['PENDING', 'RUNNING', 'DONE', 'FAILED']),
  attempts: z.number(),
  last_error: z.string().nullable(),
  result: z
    .object({
      rows: z.number(),
      size_bytes: z.number(),
      format: z.enum(['csv', 'json']),
      expires_at: z.string(),
      download_url: z.string().optional(),
    })
    .nullable(),
  created_at: z.string(),
})

const jobListSchema = z.object({ items: z.array(jobSchema), limit: z.number() })

/** 取消排队中的导出任务；RUNNING/已结束的任务返回 409 export_not_cancellable。 */
export function cancelAuditExportJob(token: string, jobId: string): Promise<{ status: string; cancelled: boolean }> {
  return request<{ status: string; cancelled: boolean }>(`/api/v1/${OPERATOR_API_PATH}/audit-exports/${encodeURIComponent(jobId)}`, {
    method: 'DELETE',
    headers: withBearer(token),
  })
}

/** 读取当前租户最近的异步导出任务，刷新页面后仍可继续下载。 */
export function listAuditExportJobs(token: string, limit = 10): Promise<AuditExportJobList> {
  return request<AuditExportJobList>(`/api/v1/${OPERATOR_API_PATH}/audit-exports?limit=${limit}`, {
    headers: withBearer(token),
  }).then((payload) => jobListSchema.parse(payload))
}