import { useEffect, useRef, useState, type CSSProperties, type FormEvent } from 'react'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, ChevronDown, Clock3, Download, Inbox, LifeBuoy, Paperclip, RefreshCw, Send, Upload, X } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { SkeletonRows } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import {
  SUPPORT_ATTACHMENT_ACCEPT,
  SUPPORT_ATTACHMENT_MAX_BYTES,
  SUPPORT_CATEGORY_LABELS,
  SUPPORT_PRIORITY_LABELS,
  SUPPORT_STATUS_LABELS,
  SUPPORT_STATUS_ORDER,
  formatSupportAttachmentSize,
  isSupportDeadlineOverdue,
  loadSupportTicketThread,
  loadSupportTickets,
  replySupportTicket,
  saveSupportAttachment,
  updateSupportTicket,
  uploadSupportAttachment,
  validateSupportAttachment,
  type SupportAttachment,
  type SupportPriority,
  type SupportStatus,
  type SupportTicket,
  type SupportTicketPatch,
} from '../../lib/apiSupport'
import { describeError } from '../../lib/errors'

// 售后工单（运营侧）：状态筛选 + 租户工单分页列表 + 详情对话。
// 权限：support.read 决定能否进入，support.manage 由页面传入的 canManage
// 控制回复、改状态、上传附件；后端仍会独立校验每个权限点。
// v0.7.0：详情展示首次响应/解决 SLA 截止时间与逾期标记，附件走 fetch + blob
// 下载（token 只在 Authorization 头里）。视觉沿用 DownloadTraceView。

const PAGE_SIZE = 20
const MESSAGE_LIMIT = 4000

type StatusFilter = SupportStatus | 'ALL'

const FILTERS: Array<{ value: StatusFilter; label: string }> = [
  { value: 'ALL', label: '全部' },
  ...SUPPORT_STATUS_ORDER.map((status) => ({ value: status as StatusFilter, label: SUPPORT_STATUS_LABELS[status] })),
]

const STATUS_PILL: Record<SupportStatus, string> = {
  OPEN: 'status-pill status-pill--draft',
  PENDING: 'status-pill status-pill--assigned',
  RESOLVED: 'status-pill status-pill--active',
  CLOSED: 'status-pill',
}

const PRIORITY_PILL: Record<SupportPriority, string> = {
  LOW: 'status-pill',
  NORMAL: 'status-pill',
  HIGH: 'status-pill status-pill--refunded',
}

const STATUS_HINT: Record<SupportStatus, string> = {
  OPEN: '买家提交后待首次处理',
  PENDING: '已有运营回复',
  RESOLVED: '买家问题已解决',
  CLOSED: '归档，不再回复',
}

const STATUS_ICON: Record<SupportStatus, typeof Inbox> = {
  OPEN: Inbox,
  PENDING: Clock3,
  RESOLVED: CheckCircle2,
  CLOSED: X,
}

const ROW_GRID = 'minmax(0, 2.2fr) minmax(0, 1.2fr) 84px 72px 140px 74px'
const TABLE_GRID: CSSProperties = { gridTemplateColumns: ROW_GRID }

const filterButtonStyle = (active: boolean): CSSProperties => ({
  display: 'inline-flex',
  alignItems: 'center',
  gap: '6px',
  minHeight: '32px',
  padding: '0 12px',
  color: active ? 'var(--white)' : 'var(--ink)',
  background: active ? 'var(--ink)' : 'var(--white)',
  border: `1px solid ${active ? 'var(--ink)' : 'var(--line)'}`,
  borderRadius: '999px',
  fontSize: '11px',
  fontWeight: 600,
  cursor: 'pointer',
})

const selectStyle: CSSProperties = {
  width: '100%',
  minHeight: '38px',
  padding: '8px 10px',
  color: 'var(--ink)',
  background: 'var(--white)',
  border: '1px solid var(--line)',
  borderRadius: '4px',
  fontSize: '12px',
}

const messageBodyStyle: CSSProperties = {
  margin: '6px 0 0',
  color: 'var(--ink)',
  fontSize: '12px',
  lineHeight: 1.7,
  whiteSpace: 'pre-wrap',
  overflowWrap: 'anywhere',
}

const attachmentRowStyle: CSSProperties = {
  display: 'flex',
  alignItems: 'center',
  gap: '8px',
  flexWrap: 'wrap',
  padding: '6px 10px',
  background: 'var(--surface-muted)',
  border: '1px solid var(--line)',
  borderRadius: '4px',
  fontSize: '12px',
}

const overdueTextStyle: CSSProperties = { color: 'var(--coral)', fontWeight: 600 }

function formatTime(value: string) {
  if (!value) return '未知时间'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

function countOf(value: string) {
  return Array.from(value).length
}

export function SupportView({ token, canManage, initialTicketId = '' }: { token: string; canManage: boolean; initialTicketId?: string }) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const [status, setStatus] = useState<StatusFilter>('ALL')
  const [selectedId, setSelectedId] = useState(initialTicketId)

  useEffect(() => {
    if (initialTicketId) setSelectedId(initialTicketId)
  }, [initialTicketId])
  const [replyBody, setReplyBody] = useState('')
  const [replyError, setReplyError] = useState('')
  const [downloadingID, setDownloadingID] = useState('')
  const [downloadError, setDownloadError] = useState('')
  const uploadFileRef = useRef<HTMLInputElement>(null)

  const list = useInfiniteQuery({
    queryKey: ['support-tickets', token, status],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => loadSupportTickets(token, { status, limit: PAGE_SIZE, offset: pageParam }),
    getNextPageParam: (lastPage) => (lastPage.has_more ? lastPage.offset + lastPage.limit : undefined),
    retry: false,
  })

  const thread = useQuery({
    queryKey: ['support-ticket', token, selectedId],
    queryFn: () => loadSupportTicketThread(token, selectedId),
    enabled: selectedId.length > 0,
    retry: false,
  })

  const invalidateList = () => queryClient.invalidateQueries({ queryKey: ['support-tickets', token] })
  const invalidateThread = (ticketID: string) => queryClient.invalidateQueries({ queryKey: ['support-ticket', token, ticketID] })

  const replyMutation = useMutation({
    mutationFn: (input: { ticketID: string; message: string }) => replySupportTicket(token, input.ticketID, input.message),
    onSuccess: async (_result, variables) => {
      setReplyBody('')
      setReplyError('')
      toast.success('回复已发送；OPEN 工单会自动进入「处理中」。')
      await Promise.all([invalidateThread(variables.ticketID), invalidateList()])
    },
    onError: (error) => setReplyError(describeError(error)),
  })

  const patchMutation = useMutation({
    mutationFn: (input: { ticketID: string; patch: SupportTicketPatch }) => updateSupportTicket(token, input.ticketID, input.patch),
    onSuccess: async (_result, variables) => {
      const parts: string[] = []
      if (variables.patch.status) parts.push(`状态改为「${SUPPORT_STATUS_LABELS[variables.patch.status]}」`)
      if (variables.patch.priority) parts.push(`优先级改为「${SUPPORT_PRIORITY_LABELS[variables.patch.priority]}」`)
      toast.success(`工单已更新：${parts.join('，')}。`)
      await Promise.all([invalidateThread(variables.ticketID), invalidateList()])
    },
    onError: (error) => toast.error(describeError(error)),
  })

  const uploadMutation = useMutation({
    mutationFn: (input: { ticketID: string; file: File }) => uploadSupportAttachment(token, input.ticketID, input.file),
    onSuccess: async (_result, variables) => {
      toast.success(`附件已上传：${variables.file.name}。`)
      if (uploadFileRef.current) uploadFileRef.current.value = ''
      await invalidateThread(variables.ticketID)
    },
    onError: (error) => toast.error(describeError(error)),
  })

  const items = list.data?.pages.flatMap((page) => page.items) ?? []
  const firstPage = list.data?.pages[0]
  const total = firstPage?.total
  const counts = firstPage?.counts
  const selectedTicket = thread.data?.ticket ?? items.find((item) => item.id === selectedId)
  const busy = replyMutation.isPending || patchMutation.isPending || uploadMutation.isPending
  const threadAttachments = thread.data?.attachments ?? []
  const now = new Date()
  const firstResponseOverdue = selectedTicket
    ? !selectedTicket.first_responded_at
      && isSupportDeadlineOverdue(selectedTicket.first_response_due, now)
      && selectedTicket.status !== 'CLOSED'
    : false
  const resolveOverdue = selectedTicket
    ? isSupportDeadlineOverdue(selectedTicket.resolve_due, now)
      && selectedTicket.status !== 'CLOSED'
      && selectedTicket.status !== 'RESOLVED'
    : false

  const countFor = (filter: StatusFilter) => {
    if (!counts) return 0
    if (filter === 'ALL') return counts.OPEN + counts.PENDING + counts.RESOLVED + counts.CLOSED
    return counts[filter] ?? 0
  }

  function changeFilter(next: StatusFilter) {
    setStatus(next)
    setSelectedId('')
    setReplyBody('')
    setReplyError('')
  }

  function selectTicket(ticket: SupportTicket) {
    setReplyBody('')
    setReplyError('')
    setSelectedId((current) => (current === ticket.id ? '' : ticket.id))
  }

  function submitReply(event: FormEvent<HTMLFormElement>, ticket: SupportTicket) {
    event.preventDefault()
    if (!canManage) {
      setReplyError('当前角色没有回复权限（support.manage），只能查看工单。')
      return
    }
    if (ticket.status === 'CLOSED') {
      setReplyError('工单已关闭，无法回复；如需继续处理请先把状态改回 OPEN 或 PENDING。')
      return
    }
    const trimmed = replyBody.trim()
    if (!trimmed) {
      setReplyError('请先填写回复内容。')
      return
    }
    if (countOf(trimmed) > MESSAGE_LIMIT) {
      setReplyError(`单次回复最多 ${MESSAGE_LIMIT} 字，请拆分后再发送。`)
      return
    }
    setReplyError('')
    replyMutation.mutate({ ticketID: ticket.id, message: trimmed })
  }

  async function downloadAttachment(attachment: SupportAttachment) {
    setDownloadError('')
    setDownloadingID(attachment.id)
    try {
      await saveSupportAttachment(token, attachment)
    } catch (error) {
      setDownloadError(describeError(error))
    } finally {
      setDownloadingID('')
    }
  }

  function uploadAttachment(ticket: SupportTicket, file: File | null) {
    if (!canManage) {
      toast.error('当前角色没有上传权限（support.manage）。')
      return
    }
    if (!file) return
    if (ticket.status === 'CLOSED') {
      toast.error('工单已关闭，先把状态改回待处理或处理中再上传附件。')
      return
    }
    const validation = validateSupportAttachment(file)
    if (validation) {
      toast.error(validation)
      return
    }
    uploadMutation.mutate({ ticketID: ticket.id, file })
  }

  return (
    <section className="audit-view">
      <div className="overview-heading">
        <div>
          <span className="section-kicker">SUPPORT DESK</span>
          <h2>售后工单</h2>
        </div>
        <span>{list.isLoading ? '正在读取工单' : total === undefined ? '按状态筛选工单' : `当前筛选 ${total} 个工单`}</span>
      </div>

      <div className="application-policy-banner">
        <LifeBuoy size={19} aria-hidden="true" />
        <div>
          <strong>工单按权益归属，租户隔离由服务端强制</strong>
          <span>
            列表只包含当前空间的工单；买家以权益后缀标识（例如「权益 ···A1B2」），不展示邮箱等个人信息。
            {canManage ? ' 回复需要 support.manage；回复后 OPEN 工单会进入「处理中」。' : ' 当前角色只读（support.read），可以查看对话但不能回复或改状态。'}
          </span>
        </div>
      </div>

      <div className="metric-grid">
        {SUPPORT_STATUS_ORDER.map((value) => {
          const Icon = STATUS_ICON[value]
          return (
            <article key={value}>
              <Icon size={17} aria-hidden="true" />
              <span>{SUPPORT_STATUS_LABELS[value]}</span>
              <strong>{counts?.[value] ?? 0}</strong>
              <small>{STATUS_HINT[value]}</small>
            </article>
          )
        })}
      </div>

      <div role="group" aria-label="按状态筛选工单" style={{ display: 'flex', flexWrap: 'wrap', gap: '8px', margin: '16px 0 14px' }}>
        {FILTERS.map((filter) => {
          const active = filter.value === status
          return (
            <button
              key={filter.value}
              type="button"
              aria-pressed={active}
              style={filterButtonStyle(active)}
              onClick={() => changeFilter(filter.value)}
            >
              {filter.label}
              <span aria-hidden="true" style={{ fontSize: '10px', opacity: 0.75 }}>{countFor(filter.value)}</span>
            </button>
          )
        })}
        <button
          className="text-icon-button"
          type="button"
          style={{ marginLeft: 'auto', alignSelf: 'center' }}
          onClick={() => void list.refetch()}
          disabled={list.isFetching}
        >
          <RefreshCw size={14} aria-hidden="true" />{list.isFetching ? '刷新中…' : '刷新'}
        </button>
      </div>

      {list.isError && <StatusMessage>{describeError(list.error)}</StatusMessage>}

      <div className="audit-table">
        <div className="audit-table-head" style={TABLE_GRID}>
          <span>主题</span><span>商品与买家</span><span>状态</span><span>优先级</span><span>最后更新</span><span>操作</span>
        </div>
        {list.isLoading ? (
          <SkeletonRows rows={5} columns={6} label="正在读取工单列表" />
        ) : items.length ? (
          items.map((ticket) => {
            const expanded = ticket.id === selectedId
            return (
              <article className="audit-row" key={ticket.id} style={{ ...TABLE_GRID, alignItems: 'center' }}>
                <span className="audit-resource">
                  <strong title={ticket.subject}>{ticket.subject}</strong>
                  <small>{SUPPORT_CATEGORY_LABELS[ticket.category]} · {ticket.message_count} 条消息</small>
                </span>
                <span className="audit-resource">
                  <strong title={ticket.product_name}>{ticket.product_name || '未知商品'}</strong>
                  <small title={ticket.buyer_label}>{ticket.buyer_label || '未知买家'}</small>
                </span>
                <span><span className={STATUS_PILL[ticket.status]}>{SUPPORT_STATUS_LABELS[ticket.status]}</span></span>
                <span><span className={PRIORITY_PILL[ticket.priority]}>{SUPPORT_PRIORITY_LABELS[ticket.priority]}</span></span>
                <span className="audit-time">{formatTime(ticket.last_message_at)}</span>
                <span>
                  <button
                    className="text-icon-button"
                    type="button"
                    aria-expanded={expanded}
                    aria-controls={`support-detail-${ticket.id}`}
                    onClick={() => selectTicket(ticket)}
                  >
                    {expanded ? '收起' : '查看对话'}
                  </button>
                </span>
              </article>
            )
          })
        ) : (
          <div className="audit-empty">
            <Inbox size={24} aria-hidden="true" />
            <strong>{status === 'ALL' ? '还没有售后工单' : `没有「${SUPPORT_STATUS_LABELS[status]}」工单`}</strong>
            <span>{status === 'ALL' ? '买家在交付页提交工单后，会按最后消息时间出现在这里。' : '换一个状态筛选，或点刷新同步最新工单。'}</span>
          </div>
        )}
      </div>

      {list.hasNextPage && (
        <button
          className="button button-secondary audit-load-more"
          type="button"
          disabled={list.isFetchingNextPage}
          onClick={() => void list.fetchNextPage()}
        >
          <ChevronDown size={15} aria-hidden="true" />{list.isFetchingNextPage ? '加载中…' : '加载更多'}
        </button>
      )}
      {!list.hasNextPage && items.length > 0 && <p className="audit-end-note">已显示 {items.length} 个工单。</p>}

      {selectedTicket && (
        <section className="admin-section" id={`support-detail-${selectedTicket.id}`} style={{ marginTop: '16px' }}>
          <div className="admin-section-heading">
            <div className="tool-icon tool-icon--blue"><LifeBuoy size={18} aria-hidden="true" /></div>
            <div>
              <span className="section-kicker">TICKET THREAD</span>
              <h2>{selectedTicket.subject}</h2>
            </div>
            <button className="text-icon-button" type="button" style={{ marginLeft: 'auto' }} onClick={() => setSelectedId('')}>
              <X size={14} aria-hidden="true" />收起详情
            </button>
          </div>

          <div className="asset-meta" style={{ flexWrap: 'wrap', marginBottom: '12px' }}>
            <span className={STATUS_PILL[selectedTicket.status]}>{SUPPORT_STATUS_LABELS[selectedTicket.status]}</span>
            <span className="meta-separator" aria-hidden="true" />
            <span>优先级 <span className={PRIORITY_PILL[selectedTicket.priority]}>{SUPPORT_PRIORITY_LABELS[selectedTicket.priority]}</span></span>
            <span className="meta-separator" aria-hidden="true" />
            <span>{SUPPORT_CATEGORY_LABELS[selectedTicket.category]}</span>
            <span className="meta-separator" aria-hidden="true" />
            <span>{selectedTicket.product_name || '未知商品'} · {selectedTicket.buyer_label || '未知买家'}</span>
            <span className="meta-separator" aria-hidden="true" />
            <span>创建 {formatTime(selectedTicket.created_at)} · 更新 {formatTime(selectedTicket.updated_at)}</span>
          </div>

          <div className="asset-meta" style={{ flexWrap: 'wrap', marginBottom: '12px' }} aria-label="工单 SLA">
            <span>
              首次响应截止 {formatTime(selectedTicket.first_response_due)}
              {selectedTicket.first_responded_at
                ? `（已于 ${formatTime(selectedTicket.first_responded_at)} 响应）`
                : '（未响应）'}
            </span>
            {firstResponseOverdue && (
              <>
                <span className="meta-separator" aria-hidden="true" />
                <span className="status-pill status-pill--refunded">
                  <AlertTriangle size={11} aria-hidden="true" /> 首次响应逾期
                </span>
              </>
            )}
            <span className="meta-separator" aria-hidden="true" />
            <span style={resolveOverdue ? overdueTextStyle : undefined}>
              解决截止 {formatTime(selectedTicket.resolve_due)}
            </span>
            {resolveOverdue && (
              <>
                <span className="meta-separator" aria-hidden="true" />
                <span className="status-pill status-pill--refunded">
                  <AlertTriangle size={11} aria-hidden="true" /> 解决逾期
                </span>
              </>
            )}
          </div>

          <div style={{ marginBottom: '12px' }}>
            <div className="asset-meta" style={{ flexWrap: 'wrap', marginBottom: '6px' }}>
              <Paperclip size={13} aria-hidden="true" />
              <span>附件 {threadAttachments.length} / 10</span>
              <span className="meta-separator" aria-hidden="true" />
              <span className="field-note" style={{ margin: 0 }}>
                PNG / JPEG / PDF / TXT / ZIP，单文件 ≤ {formatSupportAttachmentSize(SUPPORT_ATTACHMENT_MAX_BYTES)}
              </span>
            </div>
            {threadAttachments.length === 0 ? (
              <p className="field-note" style={{ margin: 0 }}>这张工单还没有附件。</p>
            ) : (
              <ul style={{ listStyle: 'none', display: 'grid', gap: '6px', margin: 0, padding: 0 }}>
                {threadAttachments.map((attachment) => (
                  <li key={attachment.id} style={attachmentRowStyle}>
                    <Paperclip size={13} aria-hidden="true" />
                    <span title={attachment.file_name} style={{ overflowWrap: 'anywhere' }}>{attachment.file_name}</span>
                    <span className="field-note" style={{ margin: 0 }}>{formatSupportAttachmentSize(attachment.size_bytes)}</span>
                    <span className="field-note" style={{ margin: 0 }}>
                      {attachment.author_kind === 'OPERATOR' ? '运营上传' : '买家上传'} · {formatTime(attachment.created_at)}
                    </span>
                    <button
                      className="text-icon-button"
                      type="button"
                      style={{ marginLeft: 'auto' }}
                      disabled={downloadingID === attachment.id}
                      onClick={() => void downloadAttachment(attachment)}
                    >
                      <Download size={13} aria-hidden="true" />
                      {downloadingID === attachment.id ? '下载中…' : '下载'}
                    </button>
                  </li>
                ))}
              </ul>
            )}
            {downloadError && <div style={{ marginTop: '8px' }}><StatusMessage>{downloadError}</StatusMessage></div>}
            {canManage && (
              <div style={{ display: 'flex', alignItems: 'center', gap: '10px', flexWrap: 'wrap', marginTop: '10px' }}>
                <input
                  ref={uploadFileRef}
                  type="file"
                  accept={SUPPORT_ATTACHMENT_ACCEPT}
                  aria-label="选择要上传的工单附件"
                  disabled={busy || selectedTicket.status === 'CLOSED'}
                  style={{ fontSize: '12px' }}
                  onChange={(event) => {
                    uploadAttachment(selectedTicket, event.target.files?.[0] ?? null)
                    if (uploadMutation.isError) event.target.value = ''
                  }}
                />
                <span className="field-note" style={{ margin: 0 }}>
                  <Upload size={12} aria-hidden="true" /> 选择文件后立即上传；工单关闭时不可上传。
                </span>
              </div>
            )}
          </div>

          {!canManage && (
            <StatusMessage kind="info">当前角色只有 support.read 权限：可以查看工单与对话，回复、改状态和改优先级需要 support.manage。</StatusMessage>
          )}

          {canManage && selectedTicket && (
            <div className="member-create-grid" style={{ gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', marginBottom: '14px' }}>
              <label>工单状态
                <select
                  aria-label="修改工单状态"
                  value={selectedTicket.status}
                  style={selectStyle}
                  disabled={busy}
                  onChange={(event) => patchMutation.mutate({ ticketID: selectedTicket.id, patch: { status: event.target.value as SupportStatus } })}
                >
                  {SUPPORT_STATUS_ORDER.map((value) => <option value={value} key={value}>{SUPPORT_STATUS_LABELS[value]}</option>)}
                </select>
              </label>
              <label>优先级
                <select
                  aria-label="修改工单优先级"
                  value={selectedTicket.priority}
                  style={selectStyle}
                  disabled={busy}
                  onChange={(event) => patchMutation.mutate({ ticketID: selectedTicket.id, patch: { priority: event.target.value as SupportPriority } })}
                >
                  <option value="LOW">低</option>
                  <option value="NORMAL">普通</option>
                  <option value="HIGH">高</option>
                </select>
              </label>
            </div>
          )}

          {thread.isError && <StatusMessage>{describeError(thread.error)}</StatusMessage>}
          {thread.isLoading && <SkeletonRows rows={4} columns={3} label="正在读取工单对话" />}

          {thread.data && (
            <>
              <ol style={{ listStyle: 'none', display: 'grid', gap: '10px', margin: '0 0 14px', padding: 0 }} aria-label={`工单「${selectedTicket.subject}」的对话记录`}>
                {thread.data.messages.length === 0 && <li className="field-note">这张工单还没有消息记录。</li>}
                {thread.data.messages.map((message) => (
                  <li
                    key={message.id}
                    style={{
                      padding: '9px 12px',
                      background: 'var(--surface-muted)',
                      borderLeft: `2px solid ${message.author_kind === 'OPERATOR' ? 'var(--blue-action)' : 'var(--border-strong)'}`,
                      borderRadius: '0 6px 6px 0',
                    }}
                  >
                    <div className="asset-meta" style={{ flexWrap: 'wrap' }}>
                      <strong style={{ color: 'var(--ink)' }}>
                        {message.author_kind === 'OPERATOR' ? `运营 · ${message.author_label}` : message.author_label}
                      </strong>
                      <span className="meta-separator" aria-hidden="true" />
                      <span>{formatTime(message.created_at)}</span>
                    </div>
                    <p style={messageBodyStyle}>{message.body}</p>
                    {(message.attachments ?? []).length > 0 && (
                      <ul style={{ listStyle: 'none', display: 'grid', gap: '6px', margin: '8px 0 0', padding: 0 }}>
                        {message.attachments.map((attachment) => (
                          <li key={attachment.id} style={attachmentRowStyle}>
                            <Paperclip size={12} aria-hidden="true" />
                            <span title={attachment.file_name} style={{ overflowWrap: 'anywhere' }}>{attachment.file_name}</span>
                            <span className="field-note" style={{ margin: 0 }}>{formatSupportAttachmentSize(attachment.size_bytes)}</span>
                            <button
                              className="text-icon-button"
                              type="button"
                              style={{ marginLeft: 'auto' }}
                              disabled={downloadingID === attachment.id}
                              onClick={() => void downloadAttachment(attachment)}
                            >
                              <Download size={12} aria-hidden="true" />
                              {downloadingID === attachment.id ? '下载中…' : '下载'}
                            </button>
                          </li>
                        ))}
                      </ul>
                    )}
                  </li>
                ))}
              </ol>

              {canManage ? (
                selectedTicket.status === 'CLOSED' ? (
                  <StatusMessage kind="info">工单已关闭：把状态改回「处理中」或「待处理」后即可继续回复。</StatusMessage>
                ) : (
                  <form className="stack-form" onSubmit={(event) => submitReply(event, selectedTicket)} noValidate>
                    <label htmlFor={`support-reply-${selectedTicket.id}`}>回复买家</label>
                    <textarea
                      id={`support-reply-${selectedTicket.id}`}
                      value={replyBody}
                      rows={3}
                      maxLength={MESSAGE_LIMIT}
                      placeholder="说明处理结果、下一步动作，或要求买家补充信息。"
                      disabled={busy}
                      aria-invalid={replyError ? true : undefined}
                      aria-describedby={replyError ? 'support-reply-error' : undefined}
                      onChange={(event) => setReplyBody(event.target.value)}
                    />
                    {replyError && <div id="support-reply-error" style={{ marginTop: '10px' }}><StatusMessage>{replyError}</StatusMessage></div>}
                    <button
                      className="button button-primary"
                      type="submit"
                      style={{ alignSelf: 'flex-start', marginTop: '10px' }}
                      disabled={busy}
                      aria-busy={replyMutation.isPending}
                    >
                      <Send size={15} aria-hidden="true" />{replyMutation.isPending ? '发送中…' : '发送回复'}
                    </button>
                  </form>
                )
              ) : (
                <p className="field-note">没有回复权限：需要 support.manage 才能在此回复买家或改状态。</p>
              )}
            </>
          )}
        </section>
      )}
    </section>
  )
}
