import { useCallback, useEffect, useState } from 'react'
import { Copy, Plus, RefreshCw, RotateCcw, Send, Trash2 } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { useToast } from '../../components/Toast'
import { describeError } from '../../lib/errors'
import {
  createWebhookEndpoint,
  deleteWebhookEndpoint,
  loadWebhookDeliveries,
  loadWebhookEndpoints,
  replayWebhookDelivery,
  rotateWebhookSecret,
  testWebhookEndpoint,
  updateWebhookEndpoint,
  webhookEventLabel,
  webhookEvents,
  webhookStatusLabel,
  type WebhookDelivery,
  type WebhookDraft,
  type WebhookEndpoint,
  type WebhookEvent,
} from '../../lib/apiWebhooks'

const emptyDraft: WebhookDraft = {
  name: '',
  url: '',
  events: ['refund.applied'],
  enabled: true,
  description: '',
}

export function WebhooksView({ token, canManage, initialEndpointId = '' }: { token: string; canManage: boolean; initialEndpointId?: string }) {
  const toast = useToast()
  const [endpoints, setEndpoints] = useState<WebhookEndpoint[]>([])
  const [deliveries, setDeliveries] = useState<WebhookDelivery[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [draft, setDraft] = useState<WebhookDraft>(emptyDraft)
  const [editingID, setEditingID] = useState('')
  const [busy, setBusy] = useState('')
  const [revealedSecret, setRevealedSecret] = useState('')
  const [deliveryFilter, setDeliveryFilter] = useState('')
  const [endpointFilter, setEndpointFilter] = useState(initialEndpointId)

  const refresh = useCallback(async () => {
    setLoading(true)
    try {
      const [endpointData, deliveryData] = await Promise.all([
        loadWebhookEndpoints(token),
        loadWebhookDeliveries(token, endpointFilter, deliveryFilter),
      ])
      setEndpoints(endpointData.items)
      setDeliveries(deliveryData.items)
      setError('')
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setLoading(false)
    }
  }, [token, deliveryFilter, endpointFilter])

  useEffect(() => {
    if (initialEndpointId) setEndpointFilter(initialEndpointId)
  }, [initialEndpointId])

  useEffect(() => {
    void refresh()
  }, [refresh])

  function startEdit(endpoint: WebhookEndpoint) {
    setEditingID(endpoint.id)
    setDraft({
      id: endpoint.id,
      name: endpoint.name,
      url: endpoint.url,
      events: endpoint.events,
      enabled: endpoint.enabled,
      description: endpoint.description,
    })
    setRevealedSecret('')
  }

  function resetDraft() {
    setEditingID('')
    setDraft(emptyDraft)
  }

  function toggleEvent(event: WebhookEvent) {
    setDraft((current) => ({
      ...current,
      events: current.events.includes(event) ? current.events.filter((item) => item !== event) : [...current.events, event],
    }))
  }

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!canManage) return
    if (!draft.name.trim() || !draft.url.trim() || draft.events.length === 0) {
      setError('填写名称、HTTPS 地址，并至少选择一个事件。')
      return
    }
    setBusy('save')
    try {
      if (editingID) {
        await updateWebhookEndpoint(token, { ...draft, id: editingID })
        toast.push('success', 'Webhook 已更新')
      } else {
        const created = await createWebhookEndpoint(token, draft)
        setRevealedSecret(created.secret)
        toast.push('success', 'Webhook 已创建，请立刻保存签名密钥')
      }
      resetDraft()
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function toggleEndpoint(endpoint: WebhookEndpoint) {
    if (!canManage) return
    setBusy(endpoint.id)
    try {
      await updateWebhookEndpoint(token, {
        id: endpoint.id,
        name: endpoint.name,
        url: endpoint.url,
        events: endpoint.events,
        enabled: !endpoint.enabled,
        description: endpoint.description,
      })
      toast.push('success', endpoint.enabled ? '端点已停用，排队中的投递已取消' : '端点已启用，新事件会重新开始投递')
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function rotate(endpoint: WebhookEndpoint) {
    if (!canManage) return
    if (!window.confirm(`轮换「${endpoint.name}」的签名密钥？旧密钥立即失效。`)) return
    setBusy(endpoint.id)
    try {
      const secret = await rotateWebhookSecret(token, endpoint.id)
      setRevealedSecret(secret)
      toast.push('success', '签名密钥已轮换')
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function remove(endpoint: WebhookEndpoint) {
    if (!canManage) return
    if (!window.confirm(`删除「${endpoint.name}」？端点会立即失效，排队投递会被取消；历史投递记录会保留。`)) return
    setBusy(endpoint.id)
    try {
      await deleteWebhookEndpoint(token, endpoint.id)
      toast.push('success', 'Webhook 已删除，历史投递保留')
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function test(endpoint: WebhookEndpoint) {
    if (!canManage) return
    setBusy(endpoint.id)
    try {
      const result = await testWebhookEndpoint(token, endpoint.id)
      toast.push(result.ok ? 'success' : 'error', result.ok ? `测试投递成功（HTTP ${result.status_code}）` : `测试投递失败：${result.error ?? `HTTP ${result.status_code}`}`)
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function replay(delivery: WebhookDelivery) {
    if (!canManage) return
    setBusy(delivery.id)
    try {
      await replayWebhookDelivery(token, delivery.id)
      toast.push('success', '已重新排队，等待下次投递')
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  async function copySecret() {
    if (!revealedSecret) return
    try {
      await navigator.clipboard.writeText(revealedSecret)
      toast.push('success', '密钥已复制')
    } catch {
      setError('复制失败，请手动选中密钥文本。')
    }
  }

  return (
    <section className="admin-section webhooks-view">
      <header className="section-heading">
        <div>
          <h2>出站 Webhook</h2>
          <p className="muted">退款与工单事件会以 HMAC 签名投递到你配置的 HTTPS 地址；失败按指数退避重试，五次后进入死信。</p>
        </div>
        <button type="button" className="ghost-button" onClick={() => void refresh()} disabled={loading}>
          <RefreshCw size={16} />刷新
        </button>
      </header>

      {error && <StatusMessage kind="error">{error}</StatusMessage>}

      {revealedSecret && (
        <div className="webhook-secret-banner">
          <div>
            <strong>签名密钥（只显示这一次）</strong>
            <code>{revealedSecret}</code>
          </div>
          <div className="webhook-secret-actions">
            <button type="button" className="ghost-button" onClick={() => void copySecret()}><Copy size={16} />复制</button>
            <button type="button" className="ghost-button" onClick={() => setRevealedSecret('')}>我已保存</button>
          </div>
        </div>
      )}

      {canManage && (
        <form className="webhook-form" onSubmit={submit}>
          <h3>{editingID ? '编辑端点' : '新增端点'}</h3>
          <div className="webhook-form-grid">
            <label>
              名称
              <input value={draft.name} maxLength={80} onChange={(event) => setDraft({ ...draft, name: event.target.value })} />
            </label>
            <label>
              HTTPS 地址
              <input value={draft.url} maxLength={2048} placeholder="https://hooks.example.com/nover" onChange={(event) => setDraft({ ...draft, url: event.target.value })} />
            </label>
            <label>
              备注
              <input value={draft.description} maxLength={300} onChange={(event) => setDraft({ ...draft, description: event.target.value })} />
            </label>
            <label className="webhook-enabled">
              <input type="checkbox" checked={draft.enabled} onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })} />
              启用
            </label>
          </div>
          <fieldset className="webhook-events">
            <legend>订阅事件</legend>
            {webhookEvents.map((event) => (
              <label key={event}>
                <input type="checkbox" checked={draft.events.includes(event)} onChange={() => toggleEvent(event)} />
                {webhookEventLabel[event]}
              </label>
            ))}
          </fieldset>
          <div className="webhook-form-actions">
            <button type="submit" className="primary-button" disabled={busy === 'save'}>
              <Plus size={16} />{editingID ? '保存修改' : '创建端点'}
            </button>
            {editingID && <button type="button" className="ghost-button" onClick={resetDraft}>取消编辑</button>}
          </div>
        </form>
      )}

      <div className="webhook-table-wrap">
        <table className="webhook-table">
          <thead>
            <tr><th>名称</th><th>地址</th><th>事件</th><th>状态</th><th>最近投递</th><th>操作</th></tr>
          </thead>
          <tbody>
            {endpoints.map((endpoint) => (
              <tr key={endpoint.id}>
                <td>{endpoint.name}{endpoint.description && <span className="muted"> · {endpoint.description}</span>}</td>
                <td className="webhook-url">{endpoint.url}</td>
                <td>{endpoint.events.map((event) => webhookEventLabel[event]).join('、')}</td>
                <td>{endpoint.enabled ? '启用' : '停用'}{endpoint.last_status && <span className="muted"> · {endpoint.last_status}</span>}</td>
                <td>{endpoint.last_delivery_at ? new Date(endpoint.last_delivery_at).toLocaleString() : '—'}{endpoint.failure_count > 0 && <span className="muted"> · 失败 {endpoint.failure_count}</span>}</td>
                <td className="webhook-actions">
                  {canManage ? (
                    <>
                      <button type="button" className="ghost-button" onClick={() => { setEndpointFilter(endpoint.id); document.getElementById('webhook-deliveries')?.scrollIntoView({ behavior: 'smooth', block: 'start' }) }}>投递</button>
                      <button type="button" className="ghost-button" disabled={busy === endpoint.id} onClick={() => void test(endpoint)}><Send size={14} />测试</button>
                      <button type="button" className="ghost-button" disabled={busy === endpoint.id} onClick={() => void toggleEndpoint(endpoint)}>{endpoint.enabled ? '停用' : '启用'}</button>
                      <button type="button" className="ghost-button" onClick={() => startEdit(endpoint)}>编辑</button>
                      <button type="button" className="ghost-button" disabled={busy === endpoint.id} onClick={() => void rotate(endpoint)}><RotateCcw size={14} />轮换密钥</button>
                      <button type="button" className="ghost-button is-danger" disabled={busy === endpoint.id} onClick={() => void remove(endpoint)}><Trash2 size={14} />删除</button>
                    </>
                  ) : <span className="muted">只读</span>}
                </td>
              </tr>
            ))}
            {!loading && endpoints.length === 0 && <tr><td colSpan={6} className="muted">还没有配置 Webhook 端点。</td></tr>}
          </tbody>
        </table>
      </div>

      <div className="webhook-deliveries" id="webhook-deliveries">
        <div className="section-heading">
          <h3>最近投递</h3>
          <div className="webhook-delivery-filters">
            {endpointFilter && (
              <button type="button" className="webhook-filter-chip" onClick={() => setEndpointFilter('')}>
                端点：{endpoints.find((item) => item.id === endpointFilter)?.name ?? '已删除'} ×
              </button>
            )}
            <label className="webhook-filter">
              状态
              <select value={deliveryFilter} onChange={(event) => setDeliveryFilter(event.target.value)}>
                <option value="">全部</option>
                {Object.entries(webhookStatusLabel).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
              </select>
            </label>
          </div>
        </div>
        <div className="webhook-table-wrap">
          <table className="webhook-table">
            <thead><tr><th>时间</th><th>端点</th><th>事件</th><th>状态</th><th>尝试</th><th>响应/错误</th><th>操作</th></tr></thead>
            <tbody>
              {deliveries.map((delivery) => (
                <tr key={delivery.id}>
                  <td>{new Date(delivery.created_at).toLocaleString()}</td>
                  <td>{delivery.endpoint_name}</td>
                  <td>{delivery.event}</td>
                  <td>{webhookStatusLabel[delivery.status]}</td>
                  <td>{delivery.attempts}</td>
                  <td>{delivery.response_status ? `HTTP ${delivery.response_status}` : delivery.last_error || '—'}</td>
                  <td>
                    {canManage && (delivery.status === 'FAILED' || delivery.status === 'DEAD') && (
                      <button type="button" className="ghost-button" disabled={busy === delivery.id} onClick={() => void replay(delivery)}>重放</button>
                    )}
                  </td>
                </tr>
              ))}
              {!loading && deliveries.length === 0 && <tr><td colSpan={7} className="muted">还没有投递记录。</td></tr>}
            </tbody>
          </table>
        </div>
      </div>
    </section>
  )
}
