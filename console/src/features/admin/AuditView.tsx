import { useEffect, useState, type FormEvent } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { ChevronDown, ChevronUp, Download, ListFilter, RefreshCw, ScrollText } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { SkeletonRows } from '../../components/Skeleton'
import { loadAuditEvents } from '../../lib/api'
import { downloadAuditExport, saveAuditExport, type AuditExportFormat } from '../../lib/apiAuditExport'
import { cancelAuditExportJob, createAuditExportJob, downloadAuditExportJob, listAuditExportJobs, loadAuditExportJob, type AuditExportJob } from '../../lib/apiAuditJob'
import { describeError } from '../../lib/errors'
import type { AuditEvent } from '../../types'

const PAGE_SIZE = 20
// 后台导出轮询节奏：2 秒一次、最多 60 次（约 2 分钟）。任务本身在服务端
// 独立执行，前端离开再回来按任务 id 仍可查询。
const JOB_POLL_INTERVAL_MS = 2000
const JOB_POLL_LIMIT = 60
// Values written by the backend admin_events table. The action filter is
// uppercased server-side; resource types match these snake_case values.
const RESOURCE_TYPES = ['product', 'product_release', 'product_image', 'asset', 'redeem_code', 'entitlement', 'member', 'operator_user', 'join_application', 'platform_settings']
const KNOWN_ACTIONS = ['PRODUCT_DRAFT_CREATED', 'PRODUCT_CONTENT_UPDATED', 'PRODUCT_STATUS_UPDATED', 'PRODUCT_RELEASE_CREATED', 'PRODUCT_RELEASE_STATUS_UPDATED', 'PRODUCT_IMAGE_UPLOADED', 'PRODUCT_IMAGE_DELETED', 'ASSET_UPLOADED', 'ASSET_DELETED', 'CODES_ISSUED', 'SUSPEND', 'RESUME', 'REVOKE', 'REFUND', 'MEMBER_CREATED', 'MEMBER_UPDATED', 'PASSWORD_CHANGED', 'JOIN_APPLICATION_REVIEWED', 'PLATFORM_SETTINGS_UPDATED']

export function AuditView({ token, initialResourceId = '' }: { token: string; initialResourceId?: string }) {
  const [actionInput, setActionInput] = useState('')
  const [resourceTypeInput, setResourceTypeInput] = useState('')
  const [resourceIDInput, setResourceIDInput] = useState(initialResourceId)
  const [filters, setFilters] = useState({ action: '', resource_type: '', resource_id: initialResourceId })
  const [exporting, setExporting] = useState<AuditExportFormat | null>(null)
  const [exportError, setExportError] = useState<string | null>(null)
  const [job, setJob] = useState<AuditExportJob | null>(null)
  const [jobBusy, setJobBusy] = useState(false)
  const [jobError, setJobError] = useState<string | null>(null)
  const [recentJobs, setRecentJobs] = useState<AuditExportJob[]>([])
  const [recentLoading, setRecentLoading] = useState(true)
  const [recentError, setRecentError] = useState<string | null>(null)
  const audit = useInfiniteQuery({
    queryKey: ['audit-events', token, filters],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => loadAuditEvents(token, { limit: PAGE_SIZE, offset: pageParam, action: filters.action, resource_type: filters.resource_type, resource_id: filters.resource_id }),
    getNextPageParam: (lastPage) => lastPage.has_more ? lastPage.offset + lastPage.limit : undefined,
    retry: false,
  })
  const items = audit.data?.pages.flatMap((page) => page.items) ?? []
  const total = audit.data?.pages[0]?.total

  useEffect(() => {
    if (!initialResourceId) return
    setResourceIDInput(initialResourceId)
    setFilters((current) => ({ ...current, resource_id: initialResourceId }))
  }, [initialResourceId])

  function applyFilters(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const next = { action: actionInput.trim(), resource_type: resourceTypeInput.trim(), resource_id: resourceIDInput.trim() }
    if (next.action === filters.action && next.resource_type === filters.resource_type && next.resource_id === filters.resource_id) {
      void audit.refetch()
      return
    }
    setFilters(next)
  }

  function resetFilters() {
    setActionInput('')
    setResourceTypeInput('')
    setResourceIDInput('')
    setFilters({ action: '', resource_type: '', resource_id: '' })
  }

  // 导出最近 1000 条事件；租户与权限都在服务端按会话判定，失败展示
  // 后端 message 与 code（describeError），成功则用响应头文件名下载。
  async function exportEvents(format: AuditExportFormat) {
    setExportError(null)
    setExporting(format)
    try {
      const download = await downloadAuditExport(token, { format, limit: 1000 })
      saveAuditExport(download)
    } catch (error) {
      setExportError(describeError(error))
    } finally {
      setExporting(null)
    }
  }

  // 后台导出的任务 id 只存在组件状态里，刷新页面就会丢失；进入页面时拉一次
  // 最近任务，用户回来仍能下载 24 小时内生成的文件。
  async function refreshRecentJobs() {
    setRecentLoading(true)
    setRecentError(null)
    try {
      const data = await listAuditExportJobs(token)
      setRecentJobs(data.items)
    } catch (error) {
      setRecentError(describeError(error))
    } finally {
      setRecentLoading(false)
    }
  }

  useEffect(() => {
    void refreshRecentJobs()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token])

  async function downloadRecentJob(target: AuditExportJob) {
    setRecentError(null)
    try {
      saveAuditExport(await downloadAuditExportJob(token, target))
    } catch (error) {
      setRecentError(describeError(error))
    }
  }

  async function cancelRecentJob(target: AuditExportJob) {
    setRecentError(null)
    try {
      await cancelAuditExportJob(token, target.id)
      await refreshRecentJobs()
    } catch (error) {
      setRecentError(describeError(error))
    }
  }

  // 后台生成大导出：创建任务后每 2 秒查询一次，最多 60 次；DONE 显示下载，
  // FAILED 显示 last_error。同步导出保持原样，两者互不影响。
  async function startBackgroundExport(format: AuditExportFormat) {
    setJobError(null)
    setJob(null)
    setJobBusy(true)
    try {
      const created = await createAuditExportJob(token, { format })
      let current: AuditExportJob = { id: created.id, status: created.status, attempts: 0, last_error: null, result: null, created_at: new Date().toISOString() }
      setJob(current)
      for (let attempt = 0; attempt < JOB_POLL_LIMIT; attempt += 1) {
        await delay(JOB_POLL_INTERVAL_MS)
        current = await loadAuditExportJob(token, created.id)
        setJob(current)
        if (current.status === 'DONE' || current.status === 'FAILED') {
          void refreshRecentJobs()
          return
        }
      }
    } catch (error) {
      setJobError(describeError(error))
    } finally {
      setJobBusy(false)
    }
  }

  async function downloadBackgroundExport() {
    if (!job) return
    setJobError(null)
    try {
      saveAuditExport(await downloadAuditExportJob(token, job))
    } catch (error) {
      setJobError(describeError(error))
    }
  }

  return <section className="audit-view">
    <div className="overview-heading"><div><span className="section-kicker">AUDIT TRAIL</span><h2>审计日志</h2></div><span>{audit.isLoading ? '正在读取记录' : total === undefined ? '只读审计视图' : `共 ${total} 条记录`}</span></div>
    <div className="application-policy-banner"><ScrollText size={19} /><div><strong>关键操作只读留痕</strong><span>审计日志按时间倒序记录成员、商品、兑换与账户安全操作。当前视图只读，不能修改或删除历史记录。</span></div></div>
    <div className="audit-export-bar">
      <span>按当前空间导出最近 1000 条审计事件，文件包含时间、操作者、动作、资源与元数据。</span>
      <div className="audit-export-actions">
        <button className="button button-secondary" type="button" onClick={() => void exportEvents('csv')} disabled={exporting !== null}><Download size={15} />{exporting === 'csv' ? '正在导出…' : '导出 CSV'}</button>
        <button className="button button-secondary" type="button" onClick={() => void exportEvents('json')} disabled={exporting !== null}><Download size={15} />{exporting === 'json' ? '正在导出…' : '导出 JSON'}</button>
      </div>
    </div>
    <div className="audit-export-job-bar">
      <span>大导出（超过同步上限 5000 条）：由后台生成 CSV/JSON，完成后 24 小时内可下载；生成期间可以离开此页，任务不会中断。</span>
      <div className="audit-export-actions">
        <button className="button button-secondary" type="button" onClick={() => void startBackgroundExport('csv')} disabled={jobBusy}><Download size={15} />后台生成 CSV</button>
        <button className="button button-secondary" type="button" onClick={() => void startBackgroundExport('json')} disabled={jobBusy}><Download size={15} />后台生成 JSON</button>
        {job?.status === 'DONE' && job.result?.download_url && <button className="button button-secondary" type="button" onClick={() => void downloadBackgroundExport()}><Download size={15} />下载后台导出</button>}
      </div>
    </div>
    {jobBusy && <p className="audit-export-job-status">已提交后台导出，正在等待生成…</p>}
    {!jobBusy && job && <p className="audit-export-job-status">{describeBackgroundJob(job)}</p>}
    {jobError && <StatusMessage>{jobError}</StatusMessage>}
    {job?.status === 'FAILED' && job.last_error && <StatusMessage>{job.last_error}</StatusMessage>}
    {exportError && <StatusMessage>{exportError}</StatusMessage>}
    <div className="audit-history">
      <div className="audit-history-head">
        <h3>最近导出任务</h3>
        <button className="button button-secondary" type="button" onClick={() => void refreshRecentJobs()} disabled={recentLoading}><RefreshCw size={15} />刷新任务</button>
      </div>
      {recentError && <StatusMessage>{recentError}</StatusMessage>}
      {recentLoading ? <p className="audit-history-empty">正在读取导出任务…</p> : recentJobs.length ? (
        <div className="audit-history-list">
          <div className="audit-history-row audit-history-row-head"><span>时间</span><span>格式</span><span>状态</span><span>结果</span><span>操作</span></div>
          {recentJobs.map((item) => (
            <div className="audit-history-row" key={item.id}>
              <span>{new Date(item.created_at).toLocaleString()}</span>
              <span>{item.result ? item.result.format.toUpperCase() : '—'}</span>
              <span>{item.status === 'FAILED' && item.last_error === 'cancelled by operator' ? '已取消' : jobStatusLabel[item.status]}{item.attempts > 1 ? ` · 第 ${item.attempts} 次` : ''}</span>
              <span>{item.result ? `${item.result.rows} 行 · ${formatBytes(item.result.size_bytes)}` : item.last_error === 'cancelled by operator' ? '操作者已取消' : item.last_error ?? '—'}</span>
              <span>{item.status === 'DONE' && item.result?.download_url
                ? <button className="button button-secondary" type="button" onClick={() => void downloadRecentJob(item)}><Download size={14} />下载</button>
                : item.status === 'PENDING'
                  ? <button className="button button-secondary" type="button" onClick={() => void cancelRecentJob(item)}>取消</button>
                  : <span className="muted">—</span>}</span>
            </div>
          ))}
        </div>
      ) : <p className="audit-history-empty">还没有后台导出任务。需要超过 5000 条记录时，用上方按钮生成。</p>}
    </div>
    <form className="audit-filter-bar" onSubmit={applyFilters}>
      <label>操作动作 action<input value={actionInput} onChange={(event) => setActionInput(event.target.value)} maxLength={64} list="audit-actions" placeholder="例如：REFUND" /><datalist id="audit-actions">{KNOWN_ACTIONS.map((action) => <option value={action} key={action} />)}</datalist></label>
      <label>资源类型 resource_type<input value={resourceTypeInput} onChange={(event) => setResourceTypeInput(event.target.value)} maxLength={64} list="audit-resource-types" placeholder="例如：redeem_code" /><datalist id="audit-resource-types">{RESOURCE_TYPES.map((type) => <option value={type} key={type} />)}</datalist></label>
      <label>资源 ID resource_id<input value={resourceIDInput} onChange={(event) => setResourceIDInput(event.target.value)} maxLength={128} placeholder="深链自动填入" /></label>
      <div className="audit-filter-actions">
        <button className="button button-secondary" type="submit" disabled={audit.isFetching}><ListFilter size={15} />查询</button>
        <button className="button button-secondary" type="button" onClick={resetFilters} disabled={audit.isFetching && !items.length}><RefreshCw size={15} />重置</button>
      </div>
    </form>
    {audit.isError && <StatusMessage>{describeError(audit.error)}</StatusMessage>}
    <div className="audit-table">
      <div className="audit-table-head"><span>时间</span><span>操作者</span><span>动作</span><span>资源</span><span>元数据</span></div>
      {audit.isLoading ? <SkeletonRows rows={5} columns={5} label="正在读取审计事件" /> : items.length ? items.map((item) => <AuditRow item={item} key={item.id} />) : <div className="audit-empty"><ScrollText size={24} /><strong>没有匹配的审计事件</strong><span>调整操作或资源类型筛选后再试。</span></div>}
    </div>
    {audit.hasNextPage && <button className="button button-secondary audit-load-more" type="button" disabled={audit.isFetchingNextPage} onClick={() => void audit.fetchNextPage()}><ChevronDown size={15} />{audit.isFetchingNextPage ? '加载中…' : '加载更多'}</button>}
    {!audit.hasNextPage && items.length > 0 && <p className="audit-end-note">已显示全部 {items.length} 条匹配记录。</p>}
  </section>
}

function AuditRow({ item }: { item: AuditEvent }) {
  const [expanded, setExpanded] = useState(false)
  const metadataText = formatMetadata(item.metadata)
  return <article className="audit-row">
    <span className="audit-time">{formatTime(item.created_at)}</span>
    <span className="audit-actor" title={item.actor}>{item.actor || '系统'}</span>
    <code className="audit-action">{item.action || '—'}</code>
    <span className="audit-resource"><strong>{item.resource_type || '—'}</strong><small title={item.resource_id}>{item.resource_id || '无资源 ID'}</small></span>
    <div className="audit-metadata">
      {metadataText ? <>
        <button className="text-icon-button" type="button" aria-expanded={expanded} onClick={() => setExpanded((value) => !value)}>{expanded ? <ChevronUp size={14} /> : <ChevronDown size={14} />}{expanded ? '收起元数据' : '展开元数据'}</button>
        {expanded && <pre>{metadataText}</pre>}
      </> : <span className="audit-muted">—</span>}
    </div>
  </article>
}

function delay(ms: number) {
  return new Promise<void>((resolve) => {
    window.setTimeout(resolve, ms)
  })
}

function describeBackgroundJob(job: AuditExportJob) {
  switch (job.status) {
    case 'PENDING':
      return `后台导出已排队（任务 ${job.id}）。`
    case 'RUNNING':
      return `后台正在生成导出文件（任务 ${job.id}，第 ${job.attempts} 次尝试）。`
    case 'DONE':
      return job.result?.download_url ? `后台导出完成：${job.result.rows} 行，24 小时内可重复下载。` : '后台导出文件已过期，请重新生成。'
    case 'FAILED':
      return '后台导出失败，可重新生成或改用同步导出。'
    default:
      return ''
  }
}

const jobStatusLabel: Record<AuditExportJob['status'], string> = {
  PENDING: '排队中',
  RUNNING: '生成中',
  DONE: '可下载',
  FAILED: '失败',
}

function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function formatTime(value: string) {
  if (!value) return '未知时间'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

function formatMetadata(metadata: unknown) {
  if (metadata === null || metadata === undefined) return ''
  if (typeof metadata === 'string') return metadata.trim()
  if (typeof metadata === 'object' && Object.keys(metadata as Record<string, unknown>).length === 0) return ''
  try {
    return JSON.stringify(metadata, null, 2)
  } catch {
    return String(metadata)
  }
}
