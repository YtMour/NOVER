import { useState, type FormEvent } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { ChevronDown, Download, ListFilter, RefreshCw } from 'lucide-react'
import { StatusMessage } from '../../components/StatusMessage'
import { SkeletonRows } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { loadDownloadEvents } from '../../lib/apiDownloads'
import { describeError } from '../../lib/errors'

const PAGE_SIZE = 20

const RESULT_LABELS: Record<string, string> = {
  STARTED: '已开始下载',
  FAILED: '下载失败',
}

function formatTime(value: string) {
  if (!value) return '未知时间'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

function resultLabel(result: string) {
  return RESULT_LABELS[result] ?? (result || '—')
}

/**
 * 下载追踪：运营按买家提供的追踪码或权益 ID 查到租户内的下载事件，
 * 用于判断「买家是否真的下载过、结果如何、关联哪个请求」。
 */
export function DownloadTraceView({ token }: { token: string }) {
  const toast = useToast()
  const [markerInput, setMarkerInput] = useState('')
  const [entitlementInput, setEntitlementInput] = useState('')
  const [filters, setFilters] = useState({ marker: '', entitlement_id: '' })
  const trace = useInfiniteQuery({
    queryKey: ['download-events', token, filters],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => loadDownloadEvents(token, {
      limit: PAGE_SIZE,
      offset: pageParam,
      marker: filters.marker,
      entitlement_id: filters.entitlement_id,
    }),
    getNextPageParam: (lastPage) => (lastPage.has_more ? lastPage.offset + lastPage.limit : undefined),
    retry: false,
  })
  const items = trace.data?.pages.flatMap((page) => page.items) ?? []
  const total = trace.data?.pages[0]?.total

  function applyFilters(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const next = { marker: markerInput.trim(), entitlement_id: entitlementInput.trim() }
    if (next.marker === filters.marker && next.entitlement_id === filters.entitlement_id) {
      void trace.refetch()
      return
    }
    setFilters(next)
  }

  function resetFilters() {
    setMarkerInput('')
    setEntitlementInput('')
    setFilters({ marker: '', entitlement_id: '' })
  }

  async function copyMarker(marker: string) {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard-unavailable')
      await navigator.clipboard.writeText(marker)
      toast.success(`已复制追踪码 ${marker}。`)
    } catch {
      toast.error('无法写入剪贴板，请手动选择追踪码复制。')
    }
  }

  return <section className="audit-view">
    <div className="overview-heading">
      <div><span className="section-kicker">DOWNLOAD TRACE</span><h2>下载追踪</h2></div>
      <span>{trace.isLoading ? '正在读取下载事件' : total === undefined ? '按追踪码或权益查询' : `共 ${total} 条事件`}</span>
    </div>
    <div className="application-policy-banner">
      <Download size={19} />
      <div><strong>买家提供追踪码即可定位下载</strong><span>追踪码以 NV 开头，共 22 位。查询范围固定为当前空间；跨租户的下载事件不会出现在结果中。</span></div>
    </div>
    <form className="audit-filter-bar" onSubmit={applyFilters}>
      <label>追踪码 marker<input value={markerInput} onChange={(event) => setMarkerInput(event.target.value)} maxLength={64} placeholder="例如：NV3f9a2c1b0d4e5f6a7b8c" /></label>
      <label>权益 ID entitlement_id<input value={entitlementInput} onChange={(event) => setEntitlementInput(event.target.value)} maxLength={64} placeholder="例如：1a2b3c4d-…" /></label>
      <div className="audit-filter-actions">
        <button className="button button-secondary" type="submit" disabled={trace.isFetching}><ListFilter size={15} />查询</button>
        <button className="button button-secondary" type="button" onClick={resetFilters} disabled={trace.isFetching && !items.length}><RefreshCw size={15} />重置</button>
      </div>
    </form>
    {trace.isError && <StatusMessage>{describeError(trace.error)}</StatusMessage>}
    <div className="audit-table">
      <div className="audit-table-head"><span>时间</span><span>追踪码</span><span>文件与版本</span><span>结果</span><span>权益与请求</span></div>
      {trace.isLoading ? <SkeletonRows rows={5} columns={5} label="正在读取下载事件" /> : items.length ? items.map((item) => <article className="audit-row" key={item.id}>
        <span className="audit-time">{formatTime(item.created_at)}</span>
        <code className="audit-action" style={{ maxWidth: '100%', overflow: 'hidden', textOverflow: 'ellipsis' }} title={item.marker || '无追踪码'}>{item.marker || '—'}</code>
        <span className="audit-resource"><strong>{item.file_name || '未知文件'}</strong><small>{item.release_version ? `版本 ${item.release_version}` : '通用文件'}</small></span>
        <span className="audit-resource"><strong>{resultLabel(item.result)}</strong><small>{item.asset_id || '无文件 ID'}</small></span>
        <div className="audit-metadata">
          <span className="audit-resource"><strong>{item.entitlement_id || '无权益'}</strong><small title={item.request_id}>{item.request_id ? `请求 ${item.request_id}` : '无请求 ID'}</small></span>
          {item.marker && <button className="text-icon-button" type="button" onClick={() => void copyMarker(item.marker)}>复制追踪码</button>}
        </div>
      </article>) : <div className="audit-empty"><Download size={24} /><strong>{filters.marker || filters.entitlement_id ? '没有匹配的下载事件' : '还没有下载事件'}</strong><span>{filters.marker || filters.entitlement_id ? '核对追踪码或权益 ID 后再查询，追踪码大小写不影响匹配。' : '买家生成下载链接并开始下载后，事件会出现在这里。'}</span></div>}
    </div>
    {trace.hasNextPage && <button className="button button-secondary audit-load-more" type="button" disabled={trace.isFetchingNextPage} onClick={() => void trace.fetchNextPage()}><ChevronDown size={15} />{trace.isFetchingNextPage ? '加载中…' : '加载更多'}</button>}
    {!trace.hasNextPage && items.length > 0 && <p className="audit-end-note">已显示全部 {items.length} 条匹配事件。</p>}
  </section>
}
