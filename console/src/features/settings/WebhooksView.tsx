import { useCallback, useEffect, useState } from 'react'
import { Copy, Eye, FlaskConical, Inbox, Pencil, Plus, Power, RefreshCw, RotateCcw, Trash2, X } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { useConfirm } from '../../components/ConfirmDialog'
import { useToast } from '../../components/Toast'
import { describeError } from '../../lib/errors'
import {
  createWebhookEndpoint,
  deleteWebhookEndpoint,
  loadWebhookDeliveries,
  loadWebhookEndpoints,
  loadWebhookStats,
  replayWebhookDelivery,
  replayWebhookDeliveriesBulk,
  rotateWebhookSecret,
  testWebhookEndpoint,
  updateWebhookEndpoint,
  webhookEventLabel,
  webhookEvents,
  webhookStatusLabel,
  type WebhookDelivery,
  type WebhookDraft,
  type WebhookEndpoint,
  type WebhookEndpointStats,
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
  const confirm = useConfirm()
  const toast = useToast()
  const [endpoints, setEndpoints] = useState<WebhookEndpoint[]>([])
  const [deliveries, setDeliveries] = useState<WebhookDelivery[]>([])
  const [stats, setStats] = useState<WebhookEndpointStats[]>([])
  const [statsWindowHours, setStatsWindowHours] = useState(24)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [draft, setDraft] = useState<WebhookDraft>(emptyDraft)
  const [editingID, setEditingID] = useState('')
  const [busy, setBusy] = useState('')
  const [revealedSecret, setRevealedSecret] = useState('')
  const [deliveryFilter, setDeliveryFilter] = useState('')
  const [endpointFilter, setEndpointFilter] = useState(initialEndpointId)
  const [selectedDelivery, setSelectedDelivery] = useState<WebhookDelivery | null>(null)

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
      // 统计是新接口：旧 API 或统计查询失败时不应拖垮端点/投递主列表。
      try {
        const statsData = await loadWebhookStats(token)
        setStats(statsData.endpoints)
        setStatsWindowHours(statsData.window_hours)
      } catch {
        setStats([])
      }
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
    requestAnimationFrame(() => document.querySelector('.webhook-form')?.scrollIntoView({ behavior: 'smooth', block: 'start' }))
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
    try {
      if (new URL(draft.url).protocol !== 'https:') {
        setError('Webhook 地址必须使用 HTTPS。')
        return
      }
    } catch {
      setError('Webhook 地址格式不正确，请填写完整的 HTTPS URL。')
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
    const accepted = await confirm({
      title: `轮换「${endpoint.name}」的签名密钥？`,
      description: '接收端必须在重放前换上新密钥，否则后续投递会失败。',
      details: ['旧密钥立即失效', '排队中的投递会转为失败，需要手动重放'],
      confirmLabel: '轮换密钥',
      tone: 'danger',
    })
    if (!accepted) return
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
    const accepted = await confirm({
      title: `删除「${endpoint.name}」？`,
      description: '端点会立即失效，排队中的投递会被取消。',
      details: ['历史投递记录会保留，可继续查看', '删除后不能再用同一端点接收事件'],
      confirmLabel: '删除端点',
      tone: 'danger',
    })
    if (!accepted) return
    setBusy(endpoint.id)
    try {
      await deleteWebhookEndpoint(token, endpoint.id)
      if (endpointFilter === endpoint.id) setEndpointFilter('')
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

  // 批量重放：只回收 FAILED/DEAD（status 省略 = 两类都重放）。端点筛选存在时
  // 只作用于该端点，二次确认里把范围写清楚，避免误重放整租户。
  async function replayAllFailed() {
    if (!canManage) return
    const scope = endpointFilter
      ? `端点「${endpoints.find((item) => item.id === endpointFilter)?.name ?? '已删除'}」`
      : '全部端点'
    const accepted = await confirm({
      title: `重新排队${scope}的失败投递？`,
      description: '只处理失败待重试与死信，已完成和排队中的投递不受影响。',
      confirmLabel: '全部重放',
    })
    if (!accepted) return
    setBusy('replay-all')
    try {
      const result = await replayWebhookDeliveriesBulk(token, { endpointId: endpointFilter || undefined })
      toast.push(result.replayed > 0 ? 'success' : 'info', result.replayed > 0 ? `已重新排队 ${result.replayed} 条投递` : '没有可重放的投递')
      await refresh()
    } catch (failure) {
      setError(describeError(failure))
    } finally {
      setBusy('')
    }
  }

  useEffect(() => {
    if (!selectedDelivery) return
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') setSelectedDelivery(null)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [selectedDelivery])

  async function copyPayload(delivery: WebhookDelivery) {
    try {
      await navigator.clipboard.writeText(JSON.stringify(delivery.payload, null, 2))
      toast.push('success', 'Payload 已复制')
    } catch {
      setError('复制失败，请手动选中 Payload 文本。')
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
        <button type="button" className="button button-secondary" onClick={() => void refresh()} disabled={loading}>
          <RefreshCw size={16} />刷新
        </button>
      </header>

      {error && <StatusMessage kind="error">{error}</StatusMessage>}

      {stats.length > 0 && (
        <div style={{ display: 'grid', gap: '8px', margin: '14px 0' }}>
          <p className="section-kicker" style={{ margin: 0 }}>最近 {statsWindowHours} 小时投递概览</p>
          <div className="system-status-facts">
            {stats.map((item) => {
              const tone = item.total === 0 ? '' : item.delivered === item.total ? ' system-status-fact--ok' : ' system-status-fact--warn'
              return (
                <article key={item.endpoint_id} className={`system-status-fact${tone}`}>
                  <span style={{ minWidth: 0, overflowWrap: 'anywhere' }}>{item.name}{item.enabled ? '' : ' · 已停用'}</span>
                  <strong>{item.total === 0 ? '—' : `${item.success_rate}%`}</strong>
                  <small>
                    投递 {item.total} · 成功 {item.delivered} · 失败 {item.failed} · 死信 {item.dead}
                    {item.pending > 0 ? ` · 待投递 ${item.pending}` : ''}
                  </small>
                </article>
              )
            })}
          </div>
        </div>
      )}

      {revealedSecret && (
        <div className="webhook-secret-banner">
          <div>
            <strong>签名密钥（只显示这一次）</strong>
            <code>{revealedSecret}</code>
          </div>
          <div className="webhook-secret-actions">
            <button type="button" className="button button-secondary" onClick={() => void copySecret()}><Copy size={16} />复制</button>
            <button type="button" className="button button-secondary" onClick={() => setRevealedSecret('')}>我已保存</button>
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
            <button type="submit" className="button button-primary" disabled={busy === 'save'}>
              <Plus size={16} />{editingID ? '保存修改' : '创建端点'}
            </button>
            {editingID && <button type="button" className="button button-secondary" onClick={resetDraft}>取消编辑</button>}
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
                <td>
                  <span className={`webhook-status ${endpoint.enabled ? 'is-on' : 'is-off'}`}>{endpoint.enabled ? '启用' : '停用'}</span>
                  {endpoint.last_status && <span className="muted"> · {endpoint.last_status}</span>}
                </td>
                <td>{endpoint.last_delivery_at ? new Date(endpoint.last_delivery_at).toLocaleString() : '—'}{endpoint.failure_count > 0 && <span className="muted"> · 失败 {endpoint.failure_count}</span>}</td>
                <td className="webhook-actions">
                  {canManage ? (
                    <>
                      <button type="button" className="button button-secondary webhook-icon-button" title="查看该端点的投递记录" aria-label="查看该端点的投递记录" onClick={() => { setEndpointFilter(endpoint.id); document.getElementById('webhook-deliveries')?.scrollIntoView({ behavior: 'smooth', block: 'start' }) }}><Inbox size={14} /></button>
                      <button type="button" className="button button-secondary webhook-icon-button" title="发送测试投递" aria-label="发送测试投递" disabled={busy === endpoint.id} onClick={() => void test(endpoint)}><FlaskConical size={14} /></button>
                      <button type="button" className="button button-secondary webhook-icon-button" title={endpoint.enabled ? '停用端点' : '启用端点'} aria-label={endpoint.enabled ? '停用端点' : '启用端点'} disabled={busy === endpoint.id} onClick={() => void toggleEndpoint(endpoint)}><Power size={14} /></button>
                      <button type="button" className="button button-secondary webhook-icon-button" title="编辑端点" aria-label="编辑端点" onClick={() => startEdit(endpoint)}><Pencil size={14} /></button>
                      <button type="button" className="button button-secondary webhook-icon-button" title="轮换签名密钥" aria-label="轮换签名密钥" disabled={busy === endpoint.id} onClick={() => void rotate(endpoint)}><RotateCcw size={14} /></button>
                      <button type="button" className="button button-secondary webhook-icon-button is-danger" title="删除端点" aria-label="删除端点" disabled={busy === endpoint.id} onClick={() => void remove(endpoint)}><Trash2 size={14} /></button>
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
            {canManage && (
              <button type="button" className="button button-secondary" title="把失败待重试与死信的投递全部重新排队" disabled={busy === 'replay-all'} onClick={() => void replayAllFailed()}>
                <RotateCcw size={14} />重放全部失败
              </button>
            )}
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
                  <td><span className="webhook-delivery-status" data-status={delivery.status}>{webhookStatusLabel[delivery.status]}</span></td>
                  <td>{delivery.attempts}</td>
                  <td>{delivery.response_status ? `HTTP ${delivery.response_status}` : delivery.last_error || '—'}</td>
                  <td className="webhook-actions">
                    <button type="button" className="button button-secondary webhook-icon-button" title="查看投递详情" aria-label="查看投递详情" onClick={() => setSelectedDelivery(delivery)}><Eye size={14} /></button>
                    {canManage && (delivery.status === 'FAILED' || delivery.status === 'DEAD') && (
                      <button type="button" className="button button-secondary" disabled={busy === delivery.id} onClick={() => void replay(delivery)}>重放</button>
                    )}
                  </td>
                </tr>
              ))}
              {!loading && deliveries.length === 0 && <tr><td colSpan={7} className="muted">还没有投递记录。</td></tr>}
            </tbody>
          </table>
        </div>
      </div>

      {selectedDelivery && (
        <div className="webhook-drawer-backdrop" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) setSelectedDelivery(null) }}>
          <aside className="webhook-drawer" role="dialog" aria-modal="true" aria-label="Webhook 投递详情">
            <header className="webhook-drawer-head">
              <div>
                <span className="section-kicker">DELIVERY DETAIL</span>
                <h3>{selectedDelivery.event}</h3>
              </div>
              <button type="button" className="icon-button" onClick={() => setSelectedDelivery(null)} aria-label="关闭投递详情"><X size={16} /></button>
            </header>
            <div className="webhook-drawer-meta">
              <div><span>状态</span><strong><span className="webhook-delivery-status" data-status={selectedDelivery.status}>{webhookStatusLabel[selectedDelivery.status]}</span></strong></div>
              <div><span>端点</span><strong>{selectedDelivery.endpoint_name}</strong></div>
              <div><span>尝试</span><strong>{selectedDelivery.attempts}</strong></div>
              <div><span>创建时间</span><strong>{new Date(selectedDelivery.created_at).toLocaleString()}</strong></div>
              <div><span>下次重试</span><strong>{selectedDelivery.next_attempt_at ? new Date(selectedDelivery.next_attempt_at).toLocaleString() : '—'}</strong></div>
              <div><span>响应</span><strong>{selectedDelivery.response_status ? `HTTP ${selectedDelivery.response_status}` : '—'}</strong></div>
            </div>
            {selectedDelivery.last_error && <p className="webhook-drawer-error">{selectedDelivery.last_error}</p>}
            <div className="webhook-drawer-payload">
              <div className="webhook-drawer-payload-head">
                <h4>Payload</h4>
                <button type="button" className="button button-secondary" onClick={() => void copyPayload(selectedDelivery)}><Copy size={14} />复制 JSON</button>
              </div>
              <pre>{JSON.stringify(selectedDelivery.payload, null, 2)}</pre>
            </div>
            <footer className="webhook-drawer-actions">
              {canManage && (selectedDelivery.status === 'FAILED' || selectedDelivery.status === 'DEAD') && (
                <button type="button" className="button button-secondary" disabled={busy === selectedDelivery.id} onClick={() => { void replay(selectedDelivery); setSelectedDelivery(null) }}>重新排队</button>
              )}
              <button type="button" className="button button-primary" onClick={() => setSelectedDelivery(null)}>关闭</button>
            </footer>
          </aside>
        </div>
      )}
    </section>
  )
}
