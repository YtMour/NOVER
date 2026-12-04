import { useEffect, useState } from 'react'
import { ArrowDownToLine, CheckCircle2, Clipboard, FileArchive, FileCode2, FileText, GitBranch, LogOut, RefreshCw, ShieldCheck, Sparkles, X } from 'lucide-react'
import anime from 'animejs'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useLocation, useNavigate } from 'react-router-dom'
import { createDownloadTicket, loadDelivery } from '../../lib/api'
import { StatusMessage } from '../../components/StatusMessage'
import { DeliverySkeleton } from '../../components/Skeleton'
import { EmptyState } from '../../components/EmptyState'
import { useToast } from '../../components/Toast'
import { updatePolicyLabel } from '../../lib/productProfile'
import { DeliveryTracePanel, DeliveryUpdatesNotice } from './DeliveryTracePanel'
import { SupportPanel } from '../support/SupportPanel'
import type { Asset } from '../../types'

const DAY_MS = 86_400_000
// C 线：临期与低额度提醒的阈值。只在「还没过期、还没用完」时出现，避免和已有状态重复。
const EXPIRY_REMINDER_DAYS = 7
const LOW_QUOTA_THRESHOLD = 2

/** RedeemPage 兑换成功后通过 navigate state 传过来的兑换结果（只在一次跳转内有效）。 */
type RedeemNavigationState = { redeemed?: boolean; product_id?: string }

function formatBytes(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

function fileIcon(fileName: string) {
  const extension = fileName.split('.').pop()?.toLowerCase()
  if (['zip', '7z', 'rar', 'tar', 'gz'].includes(extension ?? '')) return FileArchive
  if (['ts', 'tsx', 'js', 'jsx', 'go', 'py', 'html', 'css'].includes(extension ?? '')) return FileCode2
  return FileText
}

function groupAssets(assets: Asset[]) {
  const groups = new Map<string, { label: string; assets: Asset[] }>()
  for (const asset of assets) {
    const key = asset.release_id || 'legacy'
    const group = groups.get(key) ?? { label: asset.release_version || '通用文件', assets: [] }
    group.assets.push(asset)
    groups.set(key, group)
  }
  return [...groups.entries()].map(([key, group]) => ({ key, ...group }))
}

function formatAccess(validUntil: string) {
  const date = new Date(validUntil)
  if (Number.isNaN(date.getTime())) return { text: `可访问至 ${validUntil}`, expired: false }
  const remaining = date.getTime() - Date.now()
  if (remaining <= 0) return { text: '已过期', expired: true }
  const days = Math.max(1, Math.ceil(remaining / DAY_MS))
  return { text: `可访问至 ${date.toLocaleDateString('zh-CN')}（还剩 ${days} 天）`, expired: false }
}

/** 剩余天数：解析失败或已过期都返回 null（提醒条不出现，过期状态由 access-state 负责）。 */
function daysUntilExpiry(validUntil: string): number | null {
  const date = new Date(validUntil)
  if (Number.isNaN(date.getTime())) return null
  const remaining = date.getTime() - Date.now()
  if (remaining <= 0) return null
  return Math.max(1, Math.ceil(remaining / DAY_MS))
}

function expiryDateText(validUntil: string) {
  const date = new Date(validUntil)
  return Number.isNaN(date.getTime()) ? validUntil : date.toLocaleDateString('zh-CN')
}

export function DeliveryPage({ token, onLogout }: { token: string; onLogout: () => void }) {
  const delivery = useQuery({ queryKey: ['delivery', token], queryFn: () => loadDelivery(token) })
  const { notify } = useToast()
  const queryClient = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()
  const redeemState = location.state as RedeemNavigationState | null
  const redeemedFlag = Boolean(redeemState?.redeemed)
  // 兑换成功横幅只在「刚刚兑换跳转过来」的那一次渲染里出现，刷新或返回都不再重复。
  const [showRedeemBanner, setShowRedeemBanner] = useState(redeemedFlag)
  const [redeemProductID] = useState(() => redeemState?.product_id)
  const downloadMutation = useMutation({
    mutationFn: (assetId: string) => createDownloadTicket(token, assetId),
    onSuccess: ({ url }) => {
      window.location.assign(url)
      // Ticket creation consumes one download credit, so refresh the quota when
      // the page stays open for an attachment download.
      void delivery.refetch()
      // 下载事件由服务端记录：让「下载记录」区块重新拉取，追踪码立刻可见。
      void queryClient.invalidateQueries({ queryKey: ['download-history', token] })
    },
    onError: (error: Error) => {
      // 下载失败属于瞬时反馈：用 toast 的 role=alert 告知，不再和页面内 StatusMessage 重复。
      notify({ kind: 'error', title: '下载未能开始', message: error.message })
    },
  })

  // 消费掉路由 state：横幅一旦置位就不再依赖它，历史记录里也不留兑换标记。
  useEffect(() => {
    if (!redeemedFlag) return
    navigate(location.pathname, { replace: true, state: null })
  }, [location.pathname, navigate, redeemedFlag])

  useEffect(() => {
    if (delivery.data && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      anime({ targets: '.asset-row', opacity: [0, 1], translateY: [5, 0], delay: anime.stagger(45), duration: 260, easing: 'easeOutQuad' })
    }
  }, [delivery.data])

  if (delivery.isLoading) return <DeliverySkeleton />
  if (delivery.isError) {
    return (
      <div className="delivery-error surface-panel">
        <StatusMessage>{delivery.error.message}</StatusMessage>
        <button className="button button-secondary" type="button" onClick={onLogout}>返回兑换</button>
      </div>
    )
  }
  const data = delivery.data!
  const latestVersion = data.product.current_release_version || data.base_version || ''
  const hasUpdate = Boolean(data.base_version && latestVersion && data.base_version !== latestVersion)
  const assetGroups = groupAssets(data.assets)
  const maxDownloads = typeof data.max_downloads === 'number' ? data.max_downloads : null
  const downloadsUsed = typeof data.downloads_used === 'number' ? data.downloads_used : 0
  const remainingDownloads = maxDownloads === null ? null : Math.max(0, maxDownloads - downloadsUsed)
  const downloadsExhausted = remainingDownloads !== null && remainingDownloads <= 0
  const access = formatAccess(data.valid_until)
  // 更新策略为 v0.3.0 新增字段：旧版交付接口不返回时直接隐藏该行。
  const deliveryUpdatePolicy = data.update_policy ? updatePolicyLabel(data.update_policy, data.update_until) : ''
  const deliveryScopeText = data.base_version
    ? data.update_policy === 'CURRENT_ONLY'
      ? '此权益包含购买起始版本的文件，不含后续更新。'
      : data.update_policy === 'TILL_DATE'
        ? '有效访问期内，可获取起始版本及更新截止日期前发布的版本。'
        : '有效访问期内，可获取起始版本及之后发布的更新文件。'
    : '此权益兼容通用文件与所有已发布版本。'
  const pendingAssetId = downloadMutation.isPending ? downloadMutation.variables : undefined
  // 提醒条：临期（≤7 天）与低额度（≤2 次）合并成一条，二者都不满足时不渲染。
  // 已过期 / 已用完走各自的状态样式与 StatusMessage，这里不重复。
  const expiringDays = access.expired ? null : daysUntilExpiry(data.valid_until)
  const expiringSoon = expiringDays !== null && expiringDays <= EXPIRY_REMINDER_DAYS
  const lowQuota = remainingDownloads !== null && remainingDownloads > 0 && remainingDownloads <= LOW_QUOTA_THRESHOLD
  const reminderText = [
    expiringSoon ? `权益将在 ${expiringDays} 天后到期（${expiryDateText(data.valid_until)}）` : '',
    lowQuota ? `仅剩 ${remainingDownloads} 次下载` : '',
  ].filter(Boolean).join('；')

  return (
    <section className="delivery-page">
      {showRedeemBanner && (
        <div className="redeem-success-banner" role="status" data-product-id={redeemProductID}>
          <span className="redeem-success-icon" aria-hidden="true"><CheckCircle2 size={18} /></span>
          <div className="redeem-success-copy">
            <strong>兑换成功</strong>
            <p>兑换码已核验，产品已进入你的交付空间。下一步：在下方文件列表点「下载」生成短时链接，或到底部的「下载记录」核对追踪码。</p>
          </div>
          <button className="icon-button redeem-success-dismiss" type="button" title="关闭兑换成功提示" aria-label="关闭兑换成功提示" onClick={() => setShowRedeemBanner(false)}><X size={16} aria-hidden="true" /></button>
        </div>
      )}
      <div className="delivery-title-row">
        <div>
          <div className="eyebrow"><span className="eyebrow-line" /> DELIVERY SPACE</div>
          <h1 className="page-title">交付空间</h1>
        </div>
        <button className="icon-button" type="button" title="退出交付空间" aria-label="退出交付空间" onClick={onLogout}><LogOut size={18} aria-hidden="true" /></button>
      </div>

      <section className="product-overview">
        <div className="product-symbol" aria-hidden="true"><span /><span /><span /></div>
        <div className="product-copy">
          <span className="section-kicker">YOUR DIGITAL PRODUCT</span>
          <h2>{data.product.name}</h2>
          {data.product.description && <p>{data.product.description}</p>}
        </div>
        <div className={`access-state${access.expired ? ' is-expired' : ''}`}><span className="state-dot" aria-hidden="true" /> <span>{access.text}</span></div>
        {maxDownloads !== null && <div className={`delivery-quota${downloadsExhausted ? ' is-exhausted' : ''}`}><ArrowDownToLine size={13} aria-hidden="true" /><span>下载额度 {downloadsUsed} / {maxDownloads}{downloadsExhausted ? '（已用完）' : `（剩余 ${remainingDownloads} 次）`}</span></div>}
      </section>

      {reminderText && (
        <div className="delivery-reminder">
          <StatusMessage kind="info">{reminderText}</StatusMessage>
        </div>
      )}

      <section className={`delivery-version-panel${hasUpdate ? ' has-update' : ''}`} aria-label="版本权益">
        <div className="delivery-version-icon">{hasUpdate ? <Sparkles size={18} aria-hidden="true" /> : <GitBranch size={18} aria-hidden="true" />}</div>
        <div className="delivery-version-copy">
          <span className="section-kicker">VERSION ENTITLEMENT</span>
          <strong>{data.base_version ? `购买起始版本 ${data.base_version}` : '历史通用权益'}</strong>
          <p>{deliveryScopeText}</p>
          {deliveryUpdatePolicy && <span className="delivery-update-policy"><RefreshCw size={12} aria-hidden="true" />{deliveryUpdatePolicy}</span>}
        </div>
        <div className="delivery-version-latest"><span>当前最新</span><strong>{latestVersion || '通用交付'}</strong>{hasUpdate && <small>有可用更新</small>}</div>
      </section>

      <DeliveryUpdatesNotice updates={data.updates ?? []} />

      <div className="content-section-heading">
        <div>
          <span className="section-kicker">FILES & RESOURCES</span>
          <h2>文件与资源 <span className="count-label">{data.assets.length}</span></h2>
        </div>
      </div>

      {downloadsExhausted && <StatusMessage kind="info">{`下载额度已用完（已用 ${downloadsUsed} / ${maxDownloads} 次）。如需继续下载，请联系卖家补充下载额度。`}</StatusMessage>}
      {data.assets.length === 0 ? (
        <EmptyState title="暂时没有可下载的文件" description="此商品暂时没有可下载的文件，稍后回到交付空间刷新即可。" />
      ) : (
        <div className="delivery-release-list">
          {assetGroups.map((group, index) => <section className="delivery-release-group" key={group.key}>
            <div className="delivery-release-heading"><div><span>{group.key === 'legacy' ? 'SHARED RESOURCES' : `RELEASE ${group.label}`}</span><h3>{group.key === 'legacy' ? group.label : `版本 ${group.label}`}</h3></div><small>{index === 0 && group.label === latestVersion ? '最新版本' : `${group.assets.length} 个文件`}</small></div>
            <div className="asset-list">{group.assets.map((asset) => <AssetRow key={asset.id} asset={asset} onDownload={() => downloadMutation.mutate(asset.id)} pending={pendingAssetId === asset.id} downloadsExhausted={downloadsExhausted} />)}</div>
          </section>)}
        </div>
      )}
      <div className="delivery-assurance"><ShieldCheck size={16} aria-hidden="true" /> 下载链接短时有效；需要重新下载时可再次生成。</div>
      <DeliveryTracePanel token={token} />
      <SupportPanel token={token} />
    </section>
  )
}

function AssetRow({ asset, onDownload, pending, downloadsExhausted }: { asset: Asset; onDownload: () => void; pending: boolean; downloadsExhausted: boolean }) {
  const { notify } = useToast()
  const Icon = fileIcon(asset.file_name)

  async function copyHash() {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard-unavailable')
      await navigator.clipboard.writeText(asset.sha256)
      notify({ kind: 'success', message: `已复制 ${asset.file_name} 的 SHA-256 校验值。` })
    } catch {
      notify({ kind: 'error', title: '复制失败', message: '无法写入剪贴板，请手动选择校验值复制。' })
    }
  }

  return (
    <article className="asset-row">
      <div className="asset-file-icon"><Icon size={19} strokeWidth={1.8} aria-hidden="true" /></div>
      <div className="asset-details">
        <h3>{asset.file_name}</h3>
        <div className="asset-meta"><span>{formatBytes(asset.size_bytes)}</span><span className="meta-separator" /><span>SHA-256</span><code>{asset.sha256.slice(0, 12)}…</code></div>
      </div>
      <button className="hash-copy" type="button" title="复制 SHA-256 校验值" aria-label={`复制 ${asset.file_name} 的 SHA-256 校验值`} onClick={() => void copyHash()}>
        <Clipboard size={15} aria-hidden="true" /> <span>校验值</span>
      </button>
      <button className="button button-download" type="button" onClick={onDownload} disabled={pending || downloadsExhausted} title={downloadsExhausted ? '下载额度已用完' : undefined}>
        <ArrowDownToLine size={16} aria-hidden="true" /><span>{pending ? '准备中' : '下载'}</span>
      </button>
    </article>
  )
}
