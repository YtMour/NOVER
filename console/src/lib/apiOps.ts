import { z } from 'zod'
import { request, withBearer } from './api'
import { OPERATOR_API_PATH } from './routes'

// 运营健康聚合（v0.10.0）。一次请求拿到控制台顶部需要的计数，避免为了
// 一个角标并发拉四个列表；租户由运营会话决定。
export type OpsHealth = {
  generated_at: string
  failed_webhooks: number
  dead_webhooks: number
  pending_webhooks: number
  failed_exports: number
  active_exports: number
  open_tickets: number
  overdue_tickets: number
  unresponded_first: number
}

const healthSchema = z.object({
  generated_at: z.string(),
  failed_webhooks: z.number(),
  dead_webhooks: z.number(),
  pending_webhooks: z.number(),
  failed_exports: z.number(),
  active_exports: z.number(),
  open_tickets: z.number(),
  overdue_tickets: z.number(),
  unresponded_first: z.number(),
})

export function loadOpsHealth(token: string): Promise<OpsHealth> {
  return request<OpsHealth>(`/api/v1/${OPERATOR_API_PATH}/ops/health`, { headers: withBearer(token) }).then((payload) => healthSchema.parse(payload))
}
