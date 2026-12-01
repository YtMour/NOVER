import { z } from 'zod'
import { ApiError } from './api'
import { OPERATOR_API_PATH } from './routes'

// 控制台出站 Webhook API（v0.9.0）。租户来自会话，前端不传 tenant。
// 创建/轮换会一次性返回明文 secret，界面必须提示“只显示这一次”。

export const webhookEvents = ['refund.applied', 'ticket.created', 'ticket.replied'] as const
export type WebhookEvent = (typeof webhookEvents)[number]
export type WebhookStatus = 'PENDING' | 'DELIVERED' | 'FAILED' | 'DEAD'

export type WebhookEndpoint = {
  id: string
  name: string
  url: string
  events: WebhookEvent[]
  enabled: boolean
  description: string
  last_delivery_at: string | null
  last_status: string
  failure_count: number
  created_at: string
  updated_at: string
}

export type WebhookDelivery = {
  id: string
  endpoint_id: string
  endpoint_name: string
  event: string
  payload: unknown
  status: WebhookStatus
  attempts: number
  next_attempt_at: string
  response_status: number | null
  last_error: string
  delivered_at: string | null
  created_at: string
}

export type WebhookDraft = {
  id?: string
  name: string
  url: string
  events: WebhookEvent[]
  enabled: boolean
  description: string
}

// 24h 聚合（GET /webhooks/stats）。window_hours 由后端固定为 24；租户来自会话，
// 前端不传 tenant，也不能指定统计窗口。
export type WebhookEndpointStats = {
  endpoint_id: string
  name: string
  url: string
  enabled: boolean
  total: number
  delivered: number
  failed: number
  dead: number
  pending: number
  success_rate: number
}

export type WebhookStats = {
  window_hours: number
  endpoints: WebhookEndpointStats[]
}

/** 批量重放只接受这两个终态，其余状态由后端拒绝。 */
export type WebhookReplayStatus = 'FAILED' | 'DEAD'

const endpointSchema = z.object({
  id: z.string(),
  name: z.string(),
  url: z.string(),
  events: z.array(z.enum(webhookEvents)),
  enabled: z.boolean(),
  description: z.string(),
  last_delivery_at: z.string().nullable(),
  last_status: z.string(),
  failure_count: z.number(),
  created_at: z.string(),
  updated_at: z.string(),
})

const deliverySchema = z.object({
  id: z.string(),
  endpoint_id: z.string(),
  endpoint_name: z.string(),
  event: z.string(),
  payload: z.unknown(),
  status: z.enum(['PENDING', 'DELIVERED', 'FAILED', 'DEAD']),
  attempts: z.number(),
  next_attempt_at: z.string(),
  response_status: z.number().nullable(),
  last_error: z.string(),
  delivered_at: z.string().nullable(),
  created_at: z.string(),
})

function apiBase() {
  const configured = import.meta.env.VITE_API_BASE_URL?.replace(/\/$/, '')
  return configured ?? ''
}

function operatorPath(suffix: string) {
  return `/api/v1/${OPERATOR_API_PATH}/webhooks${suffix}`
}

async function requestJSON<T>(token: string, method: string, path: string, body: unknown, schema: z.ZodType<T>): Promise<T> {
  let response: Response
  try {
    response = await fetch(apiBase() + path, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  } catch {
    throw new ApiError('网络连接异常，请检查网络后重试。', 'network_error', 0)
  }
  const payload = (await response.json().catch(() => ({}))) as { code?: string; message?: string }
  if (!response.ok) {
    throw new ApiError(payload.message ?? '请求没有完成，请稍后重试。', payload.code ?? 'request_failed', response.status)
  }
  return schema.parse(payload)
}

const listSchema = z.object({
  items: z.array(endpointSchema),
  total: z.number(),
  events: z.array(z.string()),
})

export function loadWebhookEndpoints(token: string) {
  return requestJSON(token, 'GET', operatorPath(''), undefined, listSchema)
}

const secretSchema = z.object({ secret: z.string() })
const createdSchema = z.object({ webhook: endpointSchema, secret: z.string() })

export async function createWebhookEndpoint(token: string, draft: WebhookDraft) {
  const result = await requestJSON(token, 'POST', operatorPath(''), {
    name: draft.name,
    url: draft.url,
    events: draft.events,
    enabled: draft.enabled,
    description: draft.description,
  }, createdSchema)
  return result
}

export async function updateWebhookEndpoint(token: string, draft: WebhookDraft & { id: string }) {
  const result = await requestJSON(token, 'PUT', operatorPath(`/${draft.id}`), {
    name: draft.name,
    url: draft.url,
    events: draft.events,
    enabled: draft.enabled,
    description: draft.description,
  }, z.object({ webhook: endpointSchema }))
  return result.webhook
}

export async function deleteWebhookEndpoint(token: string, id: string) {
  await requestJSON(token, 'DELETE', operatorPath(`/${id}`), undefined, z.object({ status: z.string() }))
}

export async function rotateWebhookSecret(token: string, id: string) {
  const result = await requestJSON(token, 'POST', operatorPath(`/${id}/rotate-secret`), undefined, secretSchema)
  return result.secret
}

export async function testWebhookEndpoint(token: string, id: string) {
  return requestJSON(token, 'POST', operatorPath(`/${id}/test`), undefined, z.object({
    ok: z.boolean(),
    status_code: z.number(),
    error: z.string().optional(),
  }))
}

const deliveriesSchema = z.object({
  items: z.array(deliverySchema),
  total: z.number(),
  limit: z.number(),
  offset: z.number(),
  has_more: z.boolean(),
})

export function loadWebhookDeliveries(token: string, endpointID = '', status = '') {
  const params = new URLSearchParams({ limit: '50' })
  if (endpointID) params.set('endpoint_id', endpointID)
  if (status) params.set('status', status)
  return requestJSON(token, 'GET', operatorPath(`/deliveries?${params.toString()}`), undefined, deliveriesSchema)
}

export function replayWebhookDelivery(token: string, id: string) {
  return requestJSON(token, 'POST', operatorPath(`/deliveries/${id}/replay`), undefined, z.object({ status: z.string() }))
}

const endpointStatsSchema = z.object({
  endpoint_id: z.string(),
  name: z.string(),
  url: z.string(),
  enabled: z.boolean(),
  total: z.number(),
  delivered: z.number(),
  failed: z.number(),
  dead: z.number(),
  pending: z.number(),
  success_rate: z.number(),
})

const statsSchema = z.object({
  window_hours: z.number(),
  endpoints: z.array(endpointStatsSchema),
})

/** 最近 24h 每个端点的投递量与成功率；零投递端点也会返回（后端 LEFT JOIN）。 */
export async function loadWebhookStats(token: string): Promise<WebhookStats> {
  return requestJSON(token, 'GET', operatorPath('/stats'), undefined, statsSchema)
}

/**
 * 批量重放：只影响 FAILED/DEAD。status 省略表示两类都重放；
 * endpoint_id 省略表示本租户全部端点（停用/已删除端点由后端自动排除）。
 */
export function replayWebhookDeliveriesBulk(token: string, input: { endpointId?: string; status?: WebhookReplayStatus } = {}) {
  const payload: Record<string, string> = {}
  if (input.endpointId) payload.endpoint_id = input.endpointId
  if (input.status) payload.status = input.status
  return requestJSON(token, 'POST', operatorPath('/deliveries/replay-bulk'), payload, z.object({ replayed: z.number() }))
}

export const webhookEventLabel: Record<WebhookEvent, string> = {
  'refund.applied': '退款收权',
  'ticket.created': '工单创建',
  'ticket.replied': '工单回复',
}

export const webhookStatusLabel: Record<WebhookStatus, string> = {
  PENDING: '待投递',
  DELIVERED: '已送达',
  FAILED: '失败待重试',
  DEAD: '死信',
}
