import { useState } from 'react'
import { ArrowDownToLine, Clipboard, RefreshCw, ShieldCheck, Sparkles } from 'lucide-react'
import { useQuery } from '@tanstack/react-query'
import { loadDownloadHistory } from '../../lib/apiDeliveryTrace'
import { EmptyState } from '../../components/EmptyState'
import { StatusMessage } from '../../components/StatusMessage'
import { useToast } from '../../components/Toast'
import type { DeliveryUpdate } from '../../types'

// 可信交付面板：把买家侧「最近下载」和「追踪码」放到交付页。
// 追踪码是给运营排查用的短码（NV + 20 位十六进制），不包含票据 token 信息。

const RESULT_LABELS: Record<string, string> = {
  STARTED: '已开始下载',
  FAILED: '下载失败',
}

// 结果筛选：取值就是后端 download_events.result 的真实枚举（assets.go 只写 STARTED / FAILED）。
// 客户端过滤当前返回的这一页记录，不新增请求参数。
const RESULT_FILTERS = [
  { value: 'all', label: '全部' },
  { value: 'STARTED', label: '成功' },
  { value: 'FAILED', label: '失败' },
] as const

type ResultFilter = (typeof RESULT_FILTERS)[number]['value']

function formatTime(value: string) {
  if (!value) return '未知时间'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}

function resultLabel(result: string) {
  return RESULT_LABELS[result] ?? result
}

export function DeliveryTracePanel({ token }: { token: string }) {
  const { notify } = useToast()
  const [filter, setFilter] = useState<ResultFilter>('all')
  const history = useQuery({
    queryKey: ['download-history', token],
    queryFn: () => loadDownloadHistory(token, 20),
    enabled: token.length > 0,
    retry: false,
  })
  const items = history.data?.items ?? []
  const total = history.data?.total ?? items.length
  const visibleItems = filter === 'all' ? items : items.filter((item) => item.result === filter)
  // 服务端 total 可能大于本次拉取的条数：筛选只作用于当前列表，条数提示要说清楚。
  const filterActive = filter !== 'all'
  const fetchedAll = total <= items.length

  async function copyMarker(marker: string) {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard-unavailable')
      await navigator.clipboard.writeText(marker)
      notify({ kind: 'success', message: `已复制追踪码 ${marker}；把它发给运营即可核对这次下载。` })
    } catch {
      notify({ kind: 'error', title: '复制失败', message: '无法写入剪贴板，请手动选择追踪码复制。' })
    }
  }

  return (
    <section className="surface-panel" aria-labelledby="delivery-trace-heading">
      <div className="content-section-heading">
        <div>
          <span className="section-kicker">DOWNLOAD TRACE</span>
          <h2 id="delivery-trace-heading">下载记录 <span className="count-label">{total}</span></h2>
        </div>
        <button
          className="icon-button"
          type="button"
          title="刷新下载记录"
          aria-label="刷新下载记录"
          onClick={() => void history.refetch()}
          disabled={history.isFetching}
        >
          <RefreshCw size={16} aria-hidden="true" />
        </button>
      </div>
      <p className="field-note">每次生成下载链接都会产生一个追踪码；如果文件打不开或下载中断，把追踪码发给运营即可核对时间与结果。</p>

      {history.isError && <StatusMessage>{history.error.message}</StatusMessage>}
      {history.isLoading && <p className="loading-line" role="status">正在读取下载记录…</p>}
      {!history.isLoading && !history.isError && items.length > 0 && (
        <div className="trace-filter">
          <div className="trace-filter-pills" role="group" aria-label="按下载结果筛选">
            {RESULT_FILTERS.map((option) => {
              const count = option.value === 'all' ? items.length : items.filter((item) => item.result === option.value).length
              const active = filter === option.value
              return (
                <button
                  key={option.value}
                  type="button"
                  className={`trace-filter-pill${active ? ' is-active' : ''}`}
                  aria-pressed={active}
                  title={option.value === 'all' ? '显示全部下载记录' : `只显示${option.label}的下载记录（result=${option.value}）`}
                  onClick={() => setFilter(option.value)}
                >
                  {option.label}<span className="trace-filter-count">{count}</span>
                </button>
              )
            })}
          </div>
          {(filterActive || !fetchedAll) && (
            <p className="trace-filter-status" role="status">
              {filterActive
                ? `当前筛选：${RESULT_FILTERS.find((option) => option.value === filter)?.label ?? ''} · ${visibleItems.length} 条${fetchedAll ? '' : `（只筛最近 ${items.length} 条，共 ${total} 条）`}`
                : `只列最近 ${items.length} 条，共 ${total} 条；用下方筛选查看结果。`}
            </p>
          )}
        </div>
      )}
      {!history.isLoading && !history.isError && items.length === 0 && (
        <EmptyState
          title="还没有下载记录"
          description="生成下载链接并完成一次下载后，这里会显示追踪码与下载时间。"
        />
      )}
      {!history.isLoading && !history.isError && items.length > 0 && visibleItems.length === 0 && (
        <EmptyState
          title="当前筛选没有记录"
          description={`最近 ${items.length} 条下载记录里没有「${RESULT_FILTERS.find((option) => option.value === filter)?.label ?? ''}」的结果，切回全部即可看到所有追踪码。`}
          action={<button className="button button-secondary" type="button" onClick={() => setFilter('all')}>查看全部记录</button>}
        />
      )}
      {visibleItems.length > 0 && (
        <div className="asset-list">
          {visibleItems.map((item) => (
            <article className="asset-row" key={item.id}>
              <div className="asset-file-icon"><ArrowDownToLine size={19} strokeWidth={1.8} aria-hidden="true" /></div>
              <div className="asset-details">
                <h3>{item.file_name || '未知文件'}</h3>
                <div className="asset-meta">
                  <span>{formatTime(item.created_at)}</span>
                  <span className="meta-separator" />
                  <span>{item.release_version ? `版本 ${item.release_version}` : '通用文件'}</span>
                  <span className="meta-separator" />
                  <span>{resultLabel(item.result)}</span>
                  <span className="meta-separator" />
                  <span>追踪码</span>
                  <code>{item.marker || '—'}</code>
                </div>
              </div>
              {item.marker && (
                <button
                  className="hash-copy"
                  type="button"
                  title="复制下载追踪码"
                  aria-label={`复制追踪码 ${item.marker}`}
                  onClick={() => void copyMarker(item.marker)}
                >
                  <Clipboard size={15} aria-hidden="true" /> <span>追踪码</span>
                </button>
              )}
            </article>
          ))}
        </div>
      )}
      <div className="delivery-assurance"><ShieldCheck size={16} aria-hidden="true" /> 追踪码只用于核对下载，不包含下载链接，也不用于登录。</div>
    </section>
  )
}

/** 交付页的新版本提示：只展示权益范围内、晚于起始版本的已发布版本。 */
export function DeliveryUpdatesNotice({ updates }: { updates: DeliveryUpdate[] }) {
  if (!updates || updates.length === 0) return null
  return (
    <section className="surface-panel" aria-labelledby="delivery-updates-heading">
      <div className="content-section-heading">
        <div>
          <span className="section-kicker">NEW RELEASES</span>
          <h2 id="delivery-updates-heading">有新版本可下载 <span className="count-label">{updates.length}</span></h2>
        </div>
        <Sparkles size={18} aria-hidden="true" />
      </div>
      <p className="field-note">以下版本在本次购买的更新范围内；回到文件列表即可下载新版本文件。</p>
      <div className="delivery-release-list">
        {updates.map((update) => (
          <section className="delivery-release-group" key={update.release_id}>
            <div className="delivery-release-heading">
              <div>
                <span>RELEASE {update.version}</span>
                <h3>版本 {update.version}</h3>
              </div>
              <small>{formatTime(update.published_at)}</small>
            </div>
            {update.changelog && <p>{update.changelog}</p>}
          </section>
        ))}
      </div>
    </section>
  )
}
