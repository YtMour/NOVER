import { useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { CornerDownLeft, LifeBuoy, PackagePlus, Search, Send, Sparkles, TicketCheck, X } from 'lucide-react'
import { loadActivity, loadProducts } from '../lib/api'
import { loadSupportTickets, type SupportTicket } from '../lib/apiSupport'
import { loadWebhookEndpoints, type WebhookEndpoint } from '../lib/apiWebhooks'
import type { AdminActivity, Product } from '../types'

// 全局命令面板（v0.10.0）：⌘/Ctrl+K 打开，搜索商品、工单、Webhook 端点与页面。
// 数据按需拉取，每类最多展示 5 条；选中后用 hash 深链跳转，刷新仍可定位。
type PaletteView = 'overview' | 'products' | 'codes' | 'downloads' | 'support' | 'applications' | 'members' | 'settings' | 'webhooks' | 'account' | 'audit'

type PaletteItem = {
  key: string
  group: string
  label: string
  hint: string
  action: () => void
}

const PAGES: Array<{ view: PaletteView; label: string; permission?: string }> = [
  { view: 'overview', label: '数据总览' },
  { view: 'products', label: '商品创建', permission: 'product.write' },
  { view: 'codes', label: '兑换码管理', permission: 'code.issue' },
  { view: 'downloads', label: '下载追踪', permission: 'activity.read' },
  { view: 'support', label: '售后工单', permission: 'support.read' },
  { view: 'applications', label: '成员申请', permission: 'application.read' },
  { view: 'members', label: '成员与权限', permission: 'member.read' },
  { view: 'settings', label: '部署设置', permission: 'settings.read' },
  { view: 'webhooks', label: '出站 Webhook', permission: 'webhook.read' },
  { view: 'audit', label: '审计日志', permission: 'audit.read' },
  { view: 'account', label: '账户与安全' },
]

const GROUP_LIMIT = 5

export function CommandPalette({ token, can, onNavigate }: { token: string; can: (permission: string) => boolean; onNavigate: (view: string, focus?: string) => void }) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [cursor, setCursor] = useState(0)
  const [loading, setLoading] = useState(false)
  const [items, setItems] = useState<{ products: Product[]; tickets: SupportTicket[]; webhooks: WebhookEndpoint[]; codes: AdminActivity[] }>({ products: [], tickets: [], webhooks: [], codes: [] })
  const inputRef = useRef<HTMLInputElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    function onKeyDown(event: KeyboardEvent) {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setOpen((current) => !current)
      }
      if (event.key === 'Escape') {
        setOpen((current) => {
          if (current) triggerRef.current?.focus()
          return false
        })
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (!open) return
    setQuery('')
    setCursor(0)
    inputRef.current?.focus()
    if (token.length === 0) return
    let cancelled = false
    setLoading(true)
    void Promise.allSettled([
      can('product.read') ? loadProducts(token) : Promise.resolve({ items: [] as Product[] }),
      can('support.read') ? loadSupportTickets(token, { limit: 50 }) : Promise.resolve({ items: [] as SupportTicket[] }),
      can('webhook.read') ? loadWebhookEndpoints(token) : Promise.resolve({ items: [] as WebhookEndpoint[] }),
      can('activity.read') ? loadActivity(token) : Promise.resolve({ items: [] as AdminActivity[] }),
    ]).then(([products, tickets, webhooks, activity]) => {
      if (cancelled) return
      setItems({
        products: products.status === 'fulfilled' ? products.value.items : [],
        tickets: tickets.status === 'fulfilled' ? tickets.value.items : [],
        webhooks: webhooks.status === 'fulfilled' ? webhooks.value.items : [],
        codes: activity.status === 'fulfilled' ? activity.value.items : [],
      })
      setLoading(false)
    })
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, token])

  const results = useMemo(() => {
    const needle = query.trim().toLowerCase()
    const match = (...values: string[]) => !needle || values.some((value) => value.toLowerCase().includes(needle))
    const groups: PaletteItem[][] = []

    const products = items.products
      .filter((item) => match(item.name, item.id))
      .slice(0, GROUP_LIMIT)
      .map((item) => ({ key: `product:${item.id}`, group: '商品', label: item.name, hint: item.id, action: () => onNavigate('products', item.id) }))
    if (products.length) groups.push(products)

    const tickets = items.tickets
      .filter((item) => match(item.subject, item.buyer_label, item.id))
      .slice(0, GROUP_LIMIT)
      .map((item) => ({ key: `ticket:${item.id}`, group: '工单', label: item.subject, hint: `${item.buyer_label} · ${item.status}`, action: () => onNavigate('support', item.id) }))
    if (tickets.length) groups.push(tickets)

    const webhooks = items.webhooks
      .filter((item) => match(item.name, item.url))
      .slice(0, GROUP_LIMIT)
      .map((item) => ({ key: `webhook:${item.id}`, group: 'Webhook', label: item.name, hint: item.url, action: () => onNavigate('webhooks', item.id) }))
    if (webhooks.length) groups.push(webhooks)

    const codes = items.codes
      .filter((item) => match(item.code_id, item.code_suffix, item.product_name, item.external_order_ref))
      .slice(0, GROUP_LIMIT)
      .map((item) => ({ key: `code:${item.code_id}`, group: '兑换码', label: `${item.product_name} ···${item.code_suffix}`, hint: `${item.code_status} · ${item.code_id.slice(0, 8)}…`, action: () => onNavigate('codes', item.code_id) }))
    if (codes.length) groups.push(codes)

    const pages = PAGES
      .filter((page) => !page.permission || can(page.permission))
      .filter((page) => match(page.label, page.view))
      .map((page) => ({ key: `page:${page.view}`, group: '页面', label: page.label, hint: `#${page.view}`, action: () => onNavigate(page.view) }))
    if (pages.length) groups.push(pages)

    return groups.flat()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query, items])

  useEffect(() => {
    setCursor(0)
  }, [query])

  function close() {
    setOpen(false)
    triggerRef.current?.focus()
  }

  function choose(item: PaletteItem | undefined) {
    if (!item) return
    item.action()
    close()
  }

  function move(delta: number) {
    if (results.length === 0) return
    setCursor((current) => (current + delta + results.length) % results.length)
  }

  function onInputKeyDown(event: React.KeyboardEvent<HTMLInputElement>) {
    if (event.key === 'ArrowDown') { event.preventDefault(); move(1) }
    if (event.key === 'ArrowUp') { event.preventDefault(); move(-1) }
    if (event.key === 'Enter') { event.preventDefault(); choose(results[cursor]) }
  }

  return (
    <>
      <button ref={triggerRef} type="button" className="command-trigger" onClick={() => setOpen(true)} title="搜索与跳转（Ctrl/Cmd + K）" aria-label="打开命令面板" aria-haspopup="dialog" aria-expanded={open}>
        <Search size={15} aria-hidden="true" />
        <span>搜索</span>
        <kbd>⌘K</kbd>
      </button>
      {open && createPortal(
        <div className="command-overlay" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) close() }}>
          <div className="command-dialog" role="dialog" aria-modal="true" aria-label="命令面板">
            <div className="command-input-row">
              <Search size={17} aria-hidden="true" />
              <input
                ref={inputRef}
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                onKeyDown={onInputKeyDown}
                placeholder="搜索商品、工单、Webhook 或页面…"
                aria-label="搜索"
                aria-controls="command-results"
                aria-activedescendant={results[cursor] ? `command-${results[cursor].key}` : undefined}
              />
              <button type="button" className="icon-button" onClick={close} aria-label="关闭命令面板"><X size={16} /></button>
            </div>
            <div className="command-results" id="command-results" role="listbox" aria-label="搜索结果">
              {loading && <p className="command-empty">正在读取数据…</p>}
              {!loading && results.length === 0 && <p className="command-empty"><Sparkles size={15} /> 没有匹配项，试试商品名、工单主题或页面名。</p>}
              {results.map((item, index) => (
                <button
                  type="button"
                  role="option"
                  aria-selected={index === cursor}
                  id={`command-${item.key}`}
                  key={item.key}
                  className={`command-item ${index === cursor ? 'is-active' : ''}`}
                  onMouseEnter={() => setCursor(index)}
                  onClick={() => choose(item)}
                >
                  <span className="command-icon" aria-hidden="true">{item.group === '商品' ? <PackagePlus size={15} /> : item.group === '工单' ? <LifeBuoy size={15} /> : item.group === 'Webhook' ? <Send size={15} /> : item.group === '兑换码' ? <TicketCheck size={15} /> : <CornerDownLeft size={15} />}</span>
                  <span className="command-label"><strong>{item.label}</strong><small>{item.hint}</small></span>
                  <span className="command-group">{item.group}</span>
                </button>
              ))}
            </div>
            <div className="command-footer"><span>↑↓ 选择</span><span>Enter 打开</span><span>Esc 关闭</span></div>
          </div>
        </div>,
        document.body,
      )}
    </>
  )
}
