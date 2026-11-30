import { z } from 'zod'
import { OPERATOR_API_PATH } from './routes'
import { request, withBearer } from './api'

// 运营端下载追踪 API。类型在本模块内自包含，避免与 console/src/types.ts
// （B 线正在扩展）产生写入冲突；端点前缀复用 OPERATOR_API_PATH 常量。

export type DownloadEventRecord = {
  id: string
  marker: string
  file_name: string
  release_version: string
  result: string
  created_at: string
  entitlement_id: string
  asset_id: string
  request_id: string
}

export type DownloadEventPage = {
  items: DownloadEventRecord[]
  total: number
  limit: number
  offset: number
  has_more: boolean
}

export type DownloadEventQuery = {
  marker?: string
  entitlement_id?: string
  limit?: number
  offset?: number
}

const eventQuerySchema = z.object({
  marker: z.string().trim().max(64),
  entitlement_id: z.string().trim().max(64),
  limit: z.number().int().min(1).max(200),
  offset: z.number().int().min(0),
})

/** 租户内下载事件分页查询：追踪码 / 权益 ID 都是精确匹配，可留空。 */
export function loadDownloadEvents(token: string, query: DownloadEventQuery = {}) {
  const input = eventQuerySchema.parse({
    marker: query.marker ?? '',
    entitlement_id: query.entitlement_id ?? '',
    limit: query.limit ?? 50,
    offset: query.offset ?? 0,
  })
  const params = new URLSearchParams({ limit: String(input.limit), offset: String(input.offset) })
  if (input.marker) params.set('marker', input.marker)
  if (input.entitlement_id) params.set('entitlement_id', input.entitlement_id)
  return request<DownloadEventPage>(`/api/v1/${OPERATOR_API_PATH}/downloads?${params.toString()}`, {
    headers: withBearer(token),
  })
}
