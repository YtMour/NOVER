import { useEffect, useId, useRef, useState, type CSSProperties } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Bell, CheckCheck, Inbox, RefreshCw } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { useToast } from '../../components/Toast'
import {
  listNotifications,
  markNotificationsRead,
  type NotificationKind,
  type NotificationList,
  type OperatorNotification,
} from '../../lib/apiNotifications'
import { describeError } from '../../lib/errors'

// 运营顶栏铃铛（v0.7.0 B 线）。
// 通知由 0009 迁移里的数据库触发器产生，本组件只做三件事：
// 轮询未读数、展开最近 10 条、点击后标记已读并按 resource_type 跳到对应运营视图。
// 挂载由 Lead 在 AdminPage 顶栏完成，本组件不修改 AdminPage。

export type NotificationNavTarget = 'support' | 'downloads'

const PANEL_LIMIT = 10
const REFETCH_INTERVAL_MS = 60_000

const KIND_LABELS: Record<NotificationKind, string> = {
  TICKET_CREATED: '新工单',
  TICKET_REPLIED: '买家回复',
  REFUND_APPLIED: '退款收权',
  DOWNLOAD_FAILED: '下载失败',
}

const focusRing: CSSProperties = { outline: '2px solid var(--blue-action)', outlineOffset: '2px' }
const noFocusRing: CSSProperties = { outline: 'none' }

const wrapperStyle: CSSProperties = { position: 'relative', display: 'inline-flex' }
const bellStyle: CSSProperties = { position: 'relative' }

const badgeStyle: CSSProperties = {
  position: 'absolute',
  top: '-5px',
  right: '-5px',
  minWidth: '18px',
  height: '18px',
  padding: '0 5px',
  display: 'grid',
  placeItems: 'center',
  color: 'var(--white)',
  background: 'var(--coral)',
  border: '2px solid var(--warm)',
  borderRadius: '999px',
  fontSize: '9px',
  fontWeight: 700,
  lineHeight: 1,
  pointerEvents: 'none',
}

const panelStyle: CSSProperties = {
  position: 'absolute',
  top: 'calc(100% + 10px)',
  right: 0,
  zIndex: 40,
  width: '340px',
  maxWidth: 'calc(100vw - 32px)',
  display: 'grid',
  gap: '8px',
  padding: '12px',
  background: 'var(--white)',
  border: '1px solid var(--line)',
  borderRadius: '10px',
  boxShadow: '0 18px 40px var(--shadow-color)',
  textAlign: 'left',
}

const panelHeaderStyle: CSSProperties = {
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: '10px',
}

const panelKickerStyle: CSSProperties = {
  display: 'block',
  color: 'var(--muted)',
  fontSize: '8px',
  letterSpacing: '0.14em',
}

const panelTitleStyle: CSSProperties = { display: 'block', marginTop: '2px', fontSize: '13px', fontWeight: 650 }

const listStyle: CSSProperties = { display: 'grid', gap: '4px', margin: 0, padding: 0, listStyle: 'none', maxHeight: '360px', overflowY: 'auto' }

const listItemStyle: CSSProperties = { margin: 0 }

const itemButtonStyle: CSSProperties = {
  width: '100%',
  display: 'grid',
  gap: '3px',
  padding: '8px',
  color: 'var(--ink)',
  background: 'var(--surface-muted)',
  border: '1px solid transparent',
  borderRadius: '7px',
  textAlign: 'left',
  cursor: 'pointer',
}

const readItemStyle: CSSProperties = { background: 'transparent' }

const itemHeadStyle: CSSProperties = { display: 'flex', alignItems: 'center', gap: '6px' }

const kindTagStyle: CSSProperties = {
  padding: '1px 5px',
  color: 'var(--muted)',
  background: 'var(--warm)',
  border: '1px solid var(--line)',
  borderRadius: '3px',
  fontSize: '8px',
  fontWeight: 650,
}

const unreadDotStyle: CSSProperties = { width: '6px', height: '6px', borderRadius: '999px', background: 'var(--coral)' }

const timeStyle: CSSProperties = { marginLeft: 'auto', color: 'var(--muted)', fontSize: '8px' }

const itemTitleStyle: CSSProperties = { fontSize: '11px', fontWeight: 620, lineHeight: 1.45, overflowWrap: 'anywhere' }

const itemBodyStyle: CSSProperties = {
  display: '-webkit-box',
  WebkitLineClamp: 2,
  WebkitBoxOrient: 'vertical',
  overflow: 'hidden',
  color: 'var(--muted)',
  fontSize: '10px',
  lineHeight: 1.5,
  overflowWrap: 'anywhere',
}

const hintStyle: CSSProperties = {
  display: 'inline-flex',
  alignItems: 'center',
  gap: '5px',
  margin: 0,
  padding: '14px 0',
  color: 'var(--muted)',
  fontSize: '10px',
  justifyContent: 'center',
}

const emptyStyle: CSSProperties = {
  display: 'grid',
  justifyItems: 'center',
  gap: '4px',
  padding: '18px 8px',
  color: 'var(--muted)',
  textAlign: 'center',
  fontSize: '10px',
}

const footerStyle: CSSProperties = {
  margin: 0,
  paddingTop: '6px',
  color: 'var(--muted)',
  borderTop: '1px solid var(--line)',
  fontSize: '8px',
}

/** 通知点击后跳转到哪个运营视图；未知类型只标记已读、不跳转。 */
function targetForNotification(item: OperatorNotification): NotificationNavTarget | null {
  if (item.resource_type === 'support_ticket') return 'support'
  if (item.resource_type === 'download_event' || item.resource_type === 'download') return 'downloads'
  return null
}

function formatNotificationTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

export function NotificationBell({ token, onNavigate }: { token: string; onNavigate: (target: NotificationNavTarget) => void }) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [focusKey, setFocusKey] = useState('')
  const containerRef = useRef<HTMLDivElement>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)
  const panelId = useId()
  const queryKey = ['operator-notifications', token] as const

  const notifications = useQuery({
    queryKey,
    queryFn: () => listNotifications(token, { limit: PANEL_LIMIT, offset: 0 }),
    enabled: token.length > 0,
    refetchInterval: REFETCH_INTERVAL_MS,
    retry: false,
  })

  const markRead = useMutation({
    mutationFn: (input: { ids?: string[]; all?: boolean }) => markNotificationsRead(token, input),
    onSuccess: (result, variables) => {
      const markedIDs = variables.ids ? new Set(variables.ids) : null
      const now = new Date().toISOString()
      queryClient.setQueryData<NotificationList>(queryKey, (current) => current ? {
        ...current,
        unread: result.unread,
        items: current.items.map((item) => (!markedIDs || markedIDs.has(item.id)) && !item.read_at ? { ...item, read_at: now } : item),
      } : current)
      void queryClient.invalidateQueries({ queryKey })
    },
    onError: (error) => toast.error(describeError(error)),
  })

  // 点击外部关闭；Esc 关闭并把焦点还给铃铛，键盘用户不会丢失位置。
  useEffect(() => {
    if (!open) return
    function handlePointerDown(event: MouseEvent) {
      if (!containerRef.current?.contains(event.target as Node)) setOpen(false)
    }
    function handleKeyDown(event: KeyboardEvent) {
      if (event.key !== 'Escape') return
      setOpen(false)
      buttonRef.current?.focus()
    }
    document.addEventListener('mousedown', handlePointerDown)
    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('mousedown', handlePointerDown)
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [open])

  function togglePanel() {
    if (!open) void notifications.refetch()
    setOpen((current) => !current)
  }

  function selectNotification(item: OperatorNotification) {
    setOpen(false)
    if (!item.read_at) markRead.mutate({ ids: [item.id] })
    const target = targetForNotification(item)
    if (target) onNavigate(target)
  }

  function markAllRead() {
    if (unread === 0) return
    markRead.mutate({ all: true })
  }

  const data = notifications.data
  const unread = data?.unread ?? 0
  const badgeText = unread > 99 ? '99+' : String(unread)
  const items = data?.items.slice(0, PANEL_LIMIT) ?? []
  const bellLabel = unread > 0 ? `站内通知，${unread} 条未读` : '站内通知'

  return <div ref={containerRef} style={wrapperStyle}>
    <button
      ref={buttonRef}
      type="button"
      className="icon-button"
      style={{ ...bellStyle, ...(focusKey === 'bell' ? focusRing : noFocusRing) }}
      aria-label={bellLabel}
      aria-expanded={open}
      aria-controls={panelId}
      title={bellLabel}
      onFocus={() => setFocusKey('bell')}
      onBlur={() => setFocusKey('')}
      onClick={togglePanel}
    >
      <Bell size={18} aria-hidden="true" />
      {unread > 0 && <span style={badgeStyle} aria-hidden="true">{badgeText}</span>}
    </button>
    {unread > 0 && <span className="sr-only" aria-live="polite">{unread} 条未读通知</span>}

    {open && <div id={panelId} style={panelStyle} role="region" aria-label="站内通知">
      <div style={panelHeaderStyle}>
        <div>
          <span style={panelKickerStyle}>NOTIFICATIONS</span>
          <strong style={panelTitleStyle}>站内通知</strong>
        </div>
        <button
          type="button"
          className="text-icon-button"
          style={focusKey === 'all' ? focusRing : noFocusRing}
          onFocus={() => setFocusKey('all')}
          onBlur={() => setFocusKey('')}
          onClick={markAllRead}
          disabled={markRead.isPending || unread === 0}
          title="全部标记为已读"
        >
          <CheckCheck size={14} aria-hidden="true" />全部已读
        </button>
      </div>

      {notifications.isError && <StatusMessage>{describeError(notifications.error)}</StatusMessage>}
      {!notifications.isError && notifications.isLoading && <p style={hintStyle}>正在读取通知…</p>}
      {!notifications.isError && !notifications.isLoading && items.length === 0 && <div style={emptyStyle}>
        <Inbox size={18} aria-hidden="true" />
        <strong>暂无通知</strong>
        <span>新工单、买家回复、退款与下载失败会出现在这里。</span>
      </div>}
      {!notifications.isError && items.length > 0 && <ul style={listStyle}>
        {items.map((item) => <li key={item.id} style={listItemStyle}>
          <button
            type="button"
            style={{
              ...itemButtonStyle,
              ...(item.read_at ? readItemStyle : {}),
              ...(focusKey === item.id ? focusRing : noFocusRing),
            }}
            onFocus={() => setFocusKey(item.id)}
            onBlur={() => setFocusKey('')}
            onClick={() => selectNotification(item)}
            title={targetForNotification(item) ? '打开对应视图并标记已读' : '标记为已读'}
          >
            <span style={itemHeadStyle}>
              <span style={kindTagStyle}>{KIND_LABELS[item.kind] ?? item.kind}</span>
              {!item.read_at && <span style={unreadDotStyle} aria-hidden="true" />}
              <time style={timeStyle} dateTime={item.created_at}>{formatNotificationTime(item.created_at)}</time>
            </span>
            <strong style={itemTitleStyle}>{item.title}</strong>
            {item.body && <span style={itemBodyStyle}>{item.body}</span>}
          </button>
        </li>)}
      </ul>}
      {notifications.isFetching && !notifications.isLoading && <p style={hintStyle} aria-live="polite">
        <RefreshCw size={11} aria-hidden="true" />正在刷新…
      </p>}
      <p style={footerStyle}>每 60 秒自动刷新 · 仅显示最近 {PANEL_LIMIT} 条</p>
    </div>}
  </div>
}
