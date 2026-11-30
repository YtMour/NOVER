import { useRef, useState, type CSSProperties, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, ChevronUp, Download, LifeBuoy, Paperclip, RefreshCw, Send } from 'lucide-react'
import { ApiError } from '../../lib/api'
import {
  SUPPORT_ATTACHMENT_ACCEPT,
  SUPPORT_ATTACHMENT_MAX_BYTES,
  SUPPORT_CATEGORY_LABELS,
  SUPPORT_STATUS_LABELS,
  createSupportTicket,
  formatSupportAttachmentSize,
  listSupportTickets,
  loadSupportTicketThread,
  replySupportTicket,
  saveSupportAttachment,
  uploadSupportAttachment,
  validateSupportAttachment,
  type SupportAttachment,
  type SupportCategory,
  type SupportMessage,
  type SupportStatus,
  type SupportTicket,
  type SupportTicketInput,
} from '../../lib/apiSupport'
import { EmptyState } from '../../components/EmptyState'
import { StatusMessage } from '../../components/StatusMessage'
import { useToast } from '../../components/Toast'

// 售后支持面板：交付页内自包含的买家工单入口。
// 只读当前 access_token 对应权益的工单，没有跨权益查询入口。
// v0.7.0：创建/回复可附带单个附件，SLA 展示首次响应与解决截止时间；
// 附件下载走带 Authorization 的 fetch + blob，不把 token 拼进 URL。
// 视觉复用 .surface-panel / .stack-form / .asset-list 等既有类名，
// 少量行内样式只引用主题 token，深浅色随 data-theme 切换。

const SUBJECT_LIMIT = 120
const MESSAGE_LIMIT = 4000

const STATUS_DOT: Record<SupportStatus, string> = {
  OPEN: 'var(--amber)',
  PENDING: 'var(--blue-action)',
  RESOLVED: 'var(--green)',
  CLOSED: 'var(--muted)',
}

const selectStyle: CSSProperties = {
  width: '100%',
  minHeight: '42px',
  padding: '12px 13px',
  color: 'var(--ink)',
  background: 'var(--surface-raised)',
  border: '1px solid var(--border-strong)',
  borderRadius: '4px',
  fontSize: 'inherit',
}

const labelRowStyle: CSSProperties = {
  display: 'flex',
  alignItems: 'baseline',
  justifyContent: 'space-between',
  gap: '12px',
  marginTop: '14px',
}

const counterStyle: CSSProperties = { margin: 0, fontSize: '12px', lineHeight: 1.5 }

const messageBodyStyle: CSSProperties = {
  margin: '6px 0 0',
  color: 'var(--ink)',
  fontSize: '13px',
  lineHeight: 1.75,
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

const fileInputStyle: CSSProperties = { marginTop: '8px', fontSize: '12px' }

function formatTime(value: string) {
  if (!value) return '未知时间'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

function countOf(value: string) {
  return Array.from(value).length
}

/** 把 ApiError 的 code 一起展示，便于买家把错误码转述给运营。 */
function supportErrorText(error: unknown) {
  if (error instanceof ApiError) {
    if (!error.code || error.code === 'request_failed' || error.code === 'network_error') return error.message
    return `${error.message}（错误码：${error.code}）`
  }
  if (error instanceof Error) return error.message
  return '操作没有完成，请稍后重试。'
}

function StatusChip({ status }: { status: SupportStatus }) {
  return (
    <span
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: '5px',
        padding: '1px 8px',
        color: 'var(--ink)',
        background: 'var(--surface-muted)',
        border: '1px solid var(--border-strong)',
        borderRadius: '999px',
        fontSize: '11px',
        fontWeight: 600,
      }}
    >
      <span aria-hidden="true" style={{ width: 6, height: 6, borderRadius: '50%', background: STATUS_DOT[status] }} />
      {SUPPORT_STATUS_LABELS[status]}
    </span>
  )
}

export function SupportPanel({ token }: { token: string }) {
  const { notify } = useToast()
  const queryClient = useQueryClient()
  const [category, setCategory] = useState<SupportCategory>('DOWNLOAD')
  const [subject, setSubject] = useState('')
  const [description, setDescription] = useState('')
  const [formError, setFormError] = useState('')
  const [openTicketId, setOpenTicketId] = useState('')
  const [replyBody, setReplyBody] = useState('')
  const [replyError, setReplyError] = useState('')
  const [createFile, setCreateFile] = useState<File | null>(null)
  const [createFileError, setCreateFileError] = useState('')
  const [replyFile, setReplyFile] = useState<File | null>(null)
  const [replyFileError, setReplyFileError] = useState('')
  const [downloadError, setDownloadError] = useState('')
  const [downloadingID, setDownloadingID] = useState('')
  const subjectRef = useRef<HTMLInputElement>(null)
  const descriptionRef = useRef<HTMLTextAreaElement>(null)
  const replyRef = useRef<HTMLTextAreaElement>(null)
  const createFileRef = useRef<HTMLInputElement>(null)
  const replyFileRef = useRef<HTMLInputElement>(null)

  const tickets = useQuery({
    queryKey: ['support-tickets', token],
    queryFn: () => listSupportTickets(token),
    enabled: token.length > 0,
    retry: false,
  })

  const thread = useQuery({
    queryKey: ['support-ticket', token, openTicketId],
    queryFn: () => loadSupportTicketThread(token, openTicketId),
    enabled: token.length > 0 && openTicketId.length > 0,
    retry: false,
  })

  const createMutation = useMutation({
    mutationFn: async (input: { values: SupportTicketInput; file: File | null }) => {
      const created = await createSupportTicket(token, input.values)
      let uploadError = ''
      if (input.file) {
        try {
          await uploadSupportAttachment(token, created.ticket.id, input.file)
        } catch (error) {
          uploadError = supportErrorText(error)
        }
      }
      return { created, uploadError }
    },
    onSuccess: async ({ created, uploadError }) => {
      setSubject('')
      setDescription('')
      setCategory('DOWNLOAD')
      setFormError(uploadError ? `工单已提交，但附件上传失败：${uploadError}` : '')
      setCreateFile(null)
      setCreateFileError('')
      if (createFileRef.current) createFileRef.current.value = ''
      setReplyBody('')
      setReplyError('')
      setReplyFile(null)
      setReplyFileError('')
      if (replyFileRef.current) replyFileRef.current.value = ''
      setOpenTicketId(created.ticket.id)
      notify({ kind: 'success', title: '工单已提交', message: '运营会在这里回复你，保持本页打开或稍后回来刷新即可。' })
      await queryClient.invalidateQueries({ queryKey: ['support-tickets', token] })
      await queryClient.invalidateQueries({ queryKey: ['support-ticket', token, created.ticket.id] })
    },
    onError: (error) => setFormError(supportErrorText(error)),
  })

  const replyMutation = useMutation({
    mutationFn: async (input: { ticketID: string; message: string; file: File | null }) => {
      const result = await replySupportTicket(token, input.ticketID, input.message)
      let uploadError = ''
      if (input.file) {
        try {
          await uploadSupportAttachment(token, input.ticketID, input.file)
        } catch (error) {
          uploadError = supportErrorText(error)
        }
      }
      return { result, ticketID: input.ticketID, uploadError }
    },
    onSuccess: async ({ ticketID, uploadError }) => {
      setReplyBody('')
      setReplyError(uploadError ? `回复已发送，但附件上传失败：${uploadError}` : '')
      setReplyFile(null)
      setReplyFileError('')
      if (replyFileRef.current) replyFileRef.current.value = ''
      notify({ kind: 'success', message: '回复已发送，运营会按顺序处理这张工单。' })
      await queryClient.invalidateQueries({ queryKey: ['support-ticket', token, ticketID] })
      await queryClient.invalidateQueries({ queryKey: ['support-tickets', token] })
    },
    onError: (error) => setReplyError(supportErrorText(error)),
  })

  const items = tickets.data?.items ?? []
  const pending = createMutation.isPending || replyMutation.isPending

  function toggleTicket(ticketID: string) {
    setReplyError('')
    setReplyBody('')
    setReplyFile(null)
    setReplyFileError('')
    setDownloadError('')
    if (replyFileRef.current) replyFileRef.current.value = ''
    setOpenTicketId((current) => (current === ticketID ? '' : ticketID))
  }

  function pickCreateFile(file: File | null) {
    setCreateFile(file)
    setCreateFileError(file ? validateSupportAttachment(file) : '')
  }

  function pickReplyFile(file: File | null) {
    setReplyFile(file)
    setReplyFileError(file ? validateSupportAttachment(file) : '')
  }

  async function downloadAttachment(attachment: SupportAttachment) {
    setDownloadError('')
    setDownloadingID(attachment.id)
    try {
      await saveSupportAttachment(token, attachment)
    } catch (error) {
      setDownloadError(supportErrorText(error))
    } finally {
      setDownloadingID('')
    }
  }

  function attachmentList(attachments: SupportAttachment[], label: string) {
    if (attachments.length === 0) return null
    return (
      <div style={{ marginTop: '10px' }}>
        <p className="field-note" style={{ margin: '0 0 6px' }}>{label}（{attachments.length}）</p>
        <ul style={{ listStyle: 'none', display: 'grid', gap: '6px', margin: 0, padding: 0 }}>
          {attachments.map((attachment) => (
            <li key={attachment.id} style={attachmentRowStyle}>
              <Paperclip size={13} aria-hidden="true" />
              <span title={attachment.file_name} style={{ overflowWrap: 'anywhere' }}>{attachment.file_name}</span>
              <span className="field-note" style={{ margin: 0 }}>{formatSupportAttachmentSize(attachment.size_bytes)}</span>
              <span className="field-note" style={{ margin: 0 }}>
                {attachment.author_kind === 'OPERATOR' ? '运营上传' : '我上传'}
              </span>
              <button
                className="button button-secondary"
                type="button"
                style={{ marginLeft: 'auto', minHeight: '28px', padding: '0 10px', fontSize: '11px' }}
                disabled={downloadingID === attachment.id}
                onClick={() => void downloadAttachment(attachment)}
              >
                <Download size={13} aria-hidden="true" />
                {downloadingID === attachment.id ? '下载中…' : '下载'}
              </button>
            </li>
          ))}
        </ul>
      </div>
    )
  }

  function submitTicket(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const trimmedSubject = subject.trim()
    const trimmedDescription = description.trim()
    if (!trimmedSubject) {
      setFormError('请填写工单主题，例如「安装包解压后提示缺少文件」。')
      subjectRef.current?.focus()
      return
    }
    if (countOf(trimmedSubject) > SUBJECT_LIMIT) {
      setFormError(`工单主题最多 ${SUBJECT_LIMIT} 字，请先概括问题。`)
      subjectRef.current?.focus()
      return
    }
    if (!trimmedDescription) {
      setFormError('请描述遇到的问题；写清现象、错误提示和已经尝试过的步骤会更快定位。')
      descriptionRef.current?.focus()
      return
    }
    if (countOf(trimmedDescription) > MESSAGE_LIMIT) {
      setFormError(`问题描述最多 ${MESSAGE_LIMIT} 字，可以把日志分多次回复。`)
      descriptionRef.current?.focus()
      return
    }
    if (createFileError) {
      setFormError(createFileError)
      return
    }
    setFormError('')
    createMutation.mutate({ values: { category, subject: trimmedSubject, message: trimmedDescription }, file: createFile })
  }

  function submitReply(event: FormEvent<HTMLFormElement>, ticket: SupportTicket) {
    event.preventDefault()
    if (ticket.status === 'CLOSED') {
      setReplyError('工单已关闭，无法继续回复；如需帮助请在下方新建一张工单。')
      return
    }
    const trimmed = replyBody.trim()
    if (!trimmed) {
      setReplyError('请先填写回复内容。')
      replyRef.current?.focus()
      return
    }
    if (countOf(trimmed) > MESSAGE_LIMIT) {
      setReplyError(`单次回复最多 ${MESSAGE_LIMIT} 字，请拆分后再发送。`)
      replyRef.current?.focus()
      return
    }
    if (replyFileError) {
      setReplyError(replyFileError)
      return
    }
    setReplyError('')
    replyMutation.mutate({ ticketID: ticket.id, message: trimmed, file: replyFile })
  }

  return (
    <section className="surface-panel" aria-labelledby="support-panel-heading" style={{ padding: '26px' }}>
      <div className="content-section-heading">
        <div>
          <span className="section-kicker">AFTER-SALES SUPPORT</span>
          <h2 id="support-panel-heading">售后支持 <span className="count-label">{items.length}</span></h2>
        </div>
        <button
          className="icon-button"
          type="button"
          title="刷新工单列表"
          aria-label="刷新工单列表"
          onClick={() => void tickets.refetch()}
          disabled={tickets.isFetching}
        >
          <RefreshCw size={16} aria-hidden="true" />
        </button>
      </div>
      <p className="field-note">
        工单只关联当前交付权益，对话对买家和运营双方可见。涉及文件损坏、授权失效或退款时，请说明购买渠道与下单时间，避免在正文里粘贴完整兑换码或密码。
      </p>

      <form className="stack-form" onSubmit={submitTicket} noValidate aria-describedby={formError ? 'support-form-error' : undefined}>
        <label htmlFor="support-category">问题类别</label>
        <select
          id="support-category"
          value={category}
          style={selectStyle}
          disabled={pending}
          onChange={(event) => setCategory(event.target.value as SupportCategory)}
        >
          {(Object.keys(SUPPORT_CATEGORY_LABELS) as SupportCategory[]).map((value) => (
            <option value={value} key={value}>{SUPPORT_CATEGORY_LABELS[value]}</option>
          ))}
        </select>

        <div style={labelRowStyle}>
          <label htmlFor="support-subject" style={{ marginBottom: 0 }}>工单主题</label>
          <span className="field-note" style={counterStyle}>{countOf(subject)} / {SUBJECT_LIMIT}</span>
        </div>
        <input
          id="support-subject"
          ref={subjectRef}
          value={subject}
          maxLength={SUBJECT_LIMIT}
          placeholder="例如：解压安装包后提示缺少 dll"
          autoComplete="off"
          disabled={pending}
          aria-invalid={formError && !subject.trim() ? true : undefined}
          aria-describedby={formError ? 'support-form-error' : undefined}
          onChange={(event) => setSubject(event.target.value)}
        />

        <div style={labelRowStyle}>
          <label htmlFor="support-message" style={{ marginBottom: 0 }}>问题描述</label>
          <span className="field-note" style={counterStyle}>{countOf(description)} / {MESSAGE_LIMIT}</span>
        </div>
        <textarea
          id="support-message"
          ref={descriptionRef}
          value={description}
          rows={4}
          maxLength={MESSAGE_LIMIT}
          placeholder="发生了什么、在什么步骤出现、错误提示原文，以及已经尝试过的解决办法。"
          disabled={pending}
          aria-invalid={formError && !description.trim() ? true : undefined}
          aria-describedby={formError ? 'support-form-error' : undefined}
          onChange={(event) => setDescription(event.target.value)}
        />

        <div style={labelRowStyle}>
          <label htmlFor="support-attachment" style={{ marginBottom: 0 }}>附件（可选）</label>
          <span className="field-note" style={counterStyle}>PNG / JPEG / PDF / TXT / ZIP，≤ {formatSupportAttachmentSize(SUPPORT_ATTACHMENT_MAX_BYTES)}</span>
        </div>
        <input
          id="support-attachment"
          ref={createFileRef}
          type="file"
          accept={SUPPORT_ATTACHMENT_ACCEPT}
          style={fileInputStyle}
          disabled={pending}
          aria-invalid={createFileError ? true : undefined}
          onChange={(event) => pickCreateFile(event.target.files?.[0] ?? null)}
        />
        {createFile && !createFileError && (
          <p className="field-note" style={{ marginTop: '6px' }}>将上传：{createFile.name}（{formatSupportAttachmentSize(createFile.size)}）</p>
        )}
        {createFileError && <p className="field-note" style={{ marginTop: '6px', color: 'var(--coral)' }}>{createFileError}</p>}

        {formError && <div id="support-form-error" style={{ marginTop: '12px' }}><StatusMessage>{formError}</StatusMessage></div>}
        <button
          className="button button-primary"
          type="submit"
          style={{ alignSelf: 'flex-start', marginTop: '14px' }}
          disabled={pending}
          aria-busy={createMutation.isPending}
        >
          <Send size={15} aria-hidden="true" />
          {createMutation.isPending ? '正在提交…' : '提交工单'}
        </button>
      </form>

      <div className="content-section-heading" style={{ marginTop: '28px' }}>
        <div>
          <span className="section-kicker">MY TICKETS</span>
          <h2>我的工单 <span className="count-label">{items.length}</span></h2>
        </div>
      </div>

      {tickets.isError && <StatusMessage>{supportErrorText(tickets.error)}</StatusMessage>}
      {tickets.isLoading && <p className="loading-line" role="status">正在读取工单…</p>}
      {!tickets.isLoading && !tickets.isError && items.length === 0 && (
        <EmptyState
          title="还没有售后工单"
          description="下载、授权或退款遇到问题时，在上方提交一张工单，运营的回复会出现在这里。"
          action={<button className="button button-secondary" type="button" onClick={() => subjectRef.current?.focus()}>去填写工单</button>}
        />
      )}

      {items.length > 0 && (
        <div className="asset-list">
          {items.map((ticket) => {
            const expanded = ticket.id === openTicketId
            return (
              <div key={ticket.id} style={{ borderBottom: '1px solid var(--line)' }}>
                <article className="asset-row" style={{ flexWrap: 'wrap', alignItems: 'flex-start', gap: '12px', padding: '14px 0', borderBottom: 'none' }}>
                  <div className="asset-file-icon"><LifeBuoy size={19} strokeWidth={1.8} aria-hidden="true" /></div>
                  <div className="asset-details">
                    <h3 title={ticket.subject}>{ticket.subject}</h3>
                    <div className="asset-meta" style={{ flexWrap: 'wrap' }}>
                      <StatusChip status={ticket.status} />
                      <span className="meta-separator" aria-hidden="true" />
                      <span>{SUPPORT_CATEGORY_LABELS[ticket.category]}</span>
                      <span className="meta-separator" aria-hidden="true" />
                      <span>最后更新 {formatTime(ticket.last_message_at)}</span>
                      <span className="meta-separator" aria-hidden="true" />
                      <span>{ticket.message_count} 条消息</span>
                    </div>
                    {!expanded && ticket.last_message_preview && (
                      <p className="field-note" style={{ margin: '6px 0 0' }}>{ticket.last_message_preview}</p>
                    )}
                  </div>
                  <button
                    className="button button-secondary"
                    type="button"
                    aria-expanded={expanded}
                    aria-controls={`support-thread-${ticket.id}`}
                    onClick={() => toggleTicket(ticket.id)}
                  >
                    {expanded ? <ChevronUp size={15} aria-hidden="true" /> : <ChevronDown size={15} aria-hidden="true" />}
                    {expanded ? '收起对话' : '查看对话'}
                  </button>
                </article>

                {expanded && (
                  <div id={`support-thread-${ticket.id}`} style={{ padding: '2px 0 18px' }}>
                    {thread.isLoading && <p className="loading-line" role="status">正在读取对话…</p>}
                    {thread.isError && <StatusMessage>{supportErrorText(thread.error)}</StatusMessage>}
                    {thread.data && (
                      <>
                        <p className="field-note" style={{ margin: '0 0 10px' }}>
                          预计首次响应 {formatTime(thread.data.ticket.first_response_due)}
                          {' · '}预计解决 {formatTime(thread.data.ticket.resolve_due)}
                          {' · '}
                          {thread.data.ticket.first_responded_at
                            ? `运营已于 ${formatTime(thread.data.ticket.first_responded_at)} 首次响应`
                            : '尚未首次响应'}
                        </p>
                        <ol style={{ listStyle: 'none', display: 'grid', gap: '10px', margin: 0, padding: 0 }} aria-label={`工单「${ticket.subject}」的对话记录`}>
                          {thread.data.messages.length === 0 && <li className="field-note">这张工单还没有消息记录。</li>}
                          {thread.data.messages.map((message: SupportMessage) => (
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
                              {(message.attachments ?? []).length > 0 && attachmentList(message.attachments, '本条消息附件')}
                            </li>
                          ))}
                        </ol>

                        {attachmentList(thread.data.attachments, '工单附件')}
                        {downloadError && (
                          <div style={{ marginTop: '10px' }}><StatusMessage>{downloadError}</StatusMessage></div>
                        )}

                        {thread.data.ticket.status === 'CLOSED' ? (
                          <div style={{ marginTop: '14px' }}>
                            <StatusMessage kind="info">这张工单已关闭，不能继续回复；如有新问题请在上方新建工单。</StatusMessage>
                          </div>
                        ) : (
                          <form className="stack-form" style={{ marginTop: '14px' }} onSubmit={(event) => submitReply(event, ticket)} noValidate>
                            <label htmlFor={`support-reply-${ticket.id}`}>回复运营</label>
                            <textarea
                              id={`support-reply-${ticket.id}`}
                              ref={replyRef}
                              value={replyBody}
                              rows={3}
                              maxLength={MESSAGE_LIMIT}
                              placeholder="补充复现步骤、错误截图说明或订单信息。"
                              disabled={replyMutation.isPending}
                              aria-invalid={replyError ? true : undefined}
                              aria-describedby={replyError ? `support-reply-error-${ticket.id}` : undefined}
                              onChange={(event) => setReplyBody(event.target.value)}
                            />
                            <label htmlFor={`support-reply-file-${ticket.id}`} style={{ marginTop: '10px' }}>
                              附件（可选，≤ {formatSupportAttachmentSize(SUPPORT_ATTACHMENT_MAX_BYTES)}）
                            </label>
                            <input
                              id={`support-reply-file-${ticket.id}`}
                              ref={replyFileRef}
                              type="file"
                              accept={SUPPORT_ATTACHMENT_ACCEPT}
                              style={fileInputStyle}
                              disabled={replyMutation.isPending}
                              onChange={(event) => pickReplyFile(event.target.files?.[0] ?? null)}
                            />
                            {replyFile && !replyFileError && (
                              <p className="field-note" style={{ marginTop: '6px' }}>将上传：{replyFile.name}（{formatSupportAttachmentSize(replyFile.size)}）</p>
                            )}
                            {replyFileError && <p className="field-note" style={{ marginTop: '6px', color: 'var(--coral)' }}>{replyFileError}</p>}
                            {replyError && (
                              <div id={`support-reply-error-${ticket.id}`} style={{ marginTop: '12px' }}>
                                <StatusMessage>{replyError}</StatusMessage>
                              </div>
                            )}
                            <button
                              className="button button-primary"
                              type="submit"
                              style={{ alignSelf: 'flex-start', marginTop: '12px' }}
                              disabled={replyMutation.isPending}
                              aria-busy={replyMutation.isPending}
                            >
                              <Send size={15} aria-hidden="true" />
                              {replyMutation.isPending ? '发送中…' : '发送回复'}
                            </button>
                          </form>
                        )}
                      </>
                    )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
    </section>
  )
}
