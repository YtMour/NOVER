import { z } from 'zod'
import type { DownloadHistory } from '../types'
import { request, withBearer } from './api'

// 下载追踪 API。数据形状定义在 types.ts（DeliveryUpdate / DownloadRecord），
// 这里只负责参数校验与请求；与 lib/api.ts 的解耦让交付页可以按需挂载面板。
const historyLimitSchema = z.number().int().min(1).max(50)

/** 买家最近下载记录：仅限当前 access_token 对应的权益，按时间倒序。 */
export function loadDownloadHistory(token: string, limit = 20) {
  const bounded = historyLimitSchema.parse(limit)
  return request<DownloadHistory>(`/api/v1/delivery/downloads?limit=${bounded}`, { headers: withBearer(token) })
}
