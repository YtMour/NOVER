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
  const history = useQuery({
    queryKey: ['download-history', token],
    queryFn: () => loadDownloadHistory(token, 20),
    enabled: token.length > 0,
    retry: false,
  })
  const items = history.data?.items ?? []
  const total = history.data?.total ?? items.length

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
      {!history.isLoading && !history.isError && items.length === 0 && (
        <EmptyState
          title="还没有下载记录"
          description="生成下载链接并完成一次下载后，这里会显示追踪码与下载时间。"
        />
      )}
      {items.length > 0 && (
        <div className="asset-list">
          {items.map((item) => (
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
