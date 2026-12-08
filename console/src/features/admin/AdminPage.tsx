import { Suspense, useEffect, useMemo, useRef, useState, type ClipboardEvent, type FormEvent } from 'react'
import { flushSync } from 'react-dom'
import { AlertTriangle, Archive, ArrowDown, ArrowUp, Ban, BarChart3, Building2, Check, Clock3, Copy, Database, Download, Eye, FileUp, GitBranch, HandCoins, HardDrive, ImagePlus, KeyRound, LayoutDashboard, LifeBuoy, LockKeyhole, PackagePlus, Pause, Pencil, Plus, RefreshCw, RotateCcw, Save, ScrollText, Send, ServerCog, Settings2, ShieldCheck, TicketCheck, Trash2, UserCheck, UserCog, UsersRound, X } from 'lucide-react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, bulkCodeAction, createProduct, createProductRelease, deleteDraftAsset, deleteProductImage, issueCodes, loadActivity, loadJoinApplications, loadOperatorSession, loadPlatformSettings, loadProductAssets, loadProductImageBlob, loadProductImages, loadProductReleases, loadProducts, loadSystemStatus, operatorLogin, operatorLoginMfa, reorderProductImages, reviewJoinApplication, revokeOperatorSession, savePlatformSettings, updateCodeAction, updateProduct, updateProductImageAltText, updateProductReleaseStatus, updateProductStatus, uploadAsset, uploadProductImage, type BulkCodeSkip } from '../../lib/api'
import { analyticsCSVFilename, buildAnalyticsCSV, loadMerchantAnalytics, type AnalyticsWindowDays, type MerchantAnalytics } from '../../lib/apiAnalytics'
import { CommandPalette } from '../../components/CommandPalette'
import { OpsHealthStrip } from '../../components/OpsHealthStrip'
import { StatusMessage } from '../../components/StatusMessage'
import { SkeletonLines, SkeletonRows } from '../../components/Skeleton'
import { useConfirm } from '../../components/ConfirmDialog'
import { useToast } from '../../components/Toast'
import { confirmThen } from '../../lib/confirmThen'
import { ProductDetailView } from '../redeem/ProductDetailView'
import type { AdminActivity, AdminActivitySummary, CodeAction, JoinApplication, OperatorLoginMfaChallenge, OperatorLoginSuccess, PlatformSettings, Product, ProductDraftInput, ProductImage, ProductRelease, ProductUpdatePolicy, SystemStatus } from '../../types'
import { lazyWithPreload } from '../../lib/lazyWithPreload'
import { NotificationBell } from '../notifications/NotificationBell'
import { applicationStatusLabel, productStatusLabel, roleLabel } from './labels'
import { describeError } from '../../lib/errors'

const ADMIN_VIEWS = ['overview', 'products', 'codes', 'downloads', 'support', 'applications', 'members', 'settings', 'webhooks', 'account', 'audit'] as const
type AdminView = (typeof ADMIN_VIEWS)[number]

const webhooksRoute = lazyWithPreload(() => import('../settings/WebhooksView').then((module) => ({ default: module.WebhooksView })))
const auditRoute = lazyWithPreload(() => import('./AuditView').then((module) => ({ default: module.AuditView })))
const membersRoute = lazyWithPreload(() => import('./MembersAdminView').then((module) => ({ default: module.MembersAdminView })))
const supportRoute = lazyWithPreload(() => import('../support/SupportView').then((module) => ({ default: module.SupportView })))
const downloadTraceRoute = lazyWithPreload(() => import('../downloads/DownloadTraceView').then((module) => ({ default: module.DownloadTraceView })))
const accountRoute = lazyWithPreload(() => import('./AccountView').then((module) => ({ default: module.AccountView })))

const WebhooksView = webhooksRoute.Component
const AuditView = auditRoute.Component
const MembersAdminView = membersRoute.Component
const SupportView = supportRoute.Component
const DownloadTraceView = downloadTraceRoute.Component
const AccountView = accountRoute.Component

const VIEW_PRELOADERS: Partial<Record<AdminView, () => void>> = {
  webhooks: webhooksRoute.preload,
  audit: auditRoute.preload,
  members: membersRoute.preload,
  support: supportRoute.preload,
  downloads: downloadTraceRoute.preload,
  account: accountRoute.preload,
}

function viewPreloadProps(view: AdminView) {
  const preload = VIEW_PRELOADERS[view]
  if (!preload) return {}
  return { onPointerEnter: preload, onFocus: preload, onTouchStart: preload }
}

type ViewTransitionDocument = Document & {
  startViewTransition?: (callback: () => void) => { finished: Promise<void> }
}
let consoleViewTransitionActive = false

function runConsoleViewTransition(update: () => void) {
  const doc = document as ViewTransitionDocument
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  if (!doc.startViewTransition || reduced || consoleViewTransitionActive) {
    update()
    return
  }
  consoleViewTransitionActive = true
  try {
    const transition = doc.startViewTransition(() => {
      flushSync(update)
    })
    void transition.finished.finally(() => {
      consoleViewTransitionActive = false
    })
  } catch {
    consoleViewTransitionActive = false
    update()
  }
}

const ADMIN_VIEW_TITLES: Record<AdminView, string> = {
  overview: '数据总览',
  products: '商品创建',
  codes: '兑换码管理',
  downloads: '下载追踪',
  support: '售后工单',
  applications: '成员申请',
  members: '成员与权限',
  settings: '部署设置',
  webhooks: '出站 Webhook',
  account: '账户与安全',
  audit: '审计日志',
}

const BASE_DOCUMENT_TITLE = '知屿 NOVER · 运营控制台'

function readHashRoute(): { view: AdminView; focus: string } {
  const raw = window.location.hash.replace(/^#\/?/, '')
  const [name, query = ''] = raw.split('?')
  const lowered = name.toLowerCase()
  const view = (ADMIN_VIEWS as readonly string[]).includes(lowered) ? lowered as AdminView : 'overview'
  return { view, focus: new URLSearchParams(query).get('focus') ?? '' }
}

function routeHash(view: AdminView, focus: string) {
  return `#${view}${focus ? `?focus=${encodeURIComponent(focus)}` : ''}`
}

export function AdminPage() {
  const confirm = useConfirm()
  const toast = useToast()
  const [adminToken, setAdminToken] = useState(() => sessionStorage.getItem('nover.operatorToken') ?? '')
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [mfaChallenge, setMfaChallenge] = useState<OperatorLoginMfaChallenge | null>(null)
  const [mfaCode, setMfaCode] = useState('')
  const [useRecoveryCode, setUseRecoveryCode] = useState(false)
  const [loginError, setLoginError] = useState('')
  const [selectedId, setSelectedId] = useState('')
  const [creatingDraft, setCreatingDraft] = useState(false)
  const [createdCodes, setCreatedCodes] = useState<string[]>([])
  const [selectedCodeIds, setSelectedCodeIds] = useState<string[]>([])
  const [bulkResult, setBulkResult] = useState<{ action: CodeAction; updated: number; skipped: BulkCodeSkip[] } | null>(null)
  const [view, setView] = useState<AdminView>(() => readHashRoute().view)
  const [focusId, setFocusId] = useState(() => readHashRoute().focus)
  const queryClient = useQueryClient()
  const session = useQuery({ queryKey: ['operator-session', adminToken], queryFn: () => loadOperatorSession(adminToken), enabled: adminToken.length > 0, retry: false })
  const hasPermission = (permission: string) => session.data?.permissions.includes(permission) ?? false
  const products = useQuery({ queryKey: ['admin-products', adminToken], queryFn: () => loadProducts(adminToken), enabled: adminToken.length > 0 && hasPermission('product.read'), retry: false })
  const activity = useQuery({ queryKey: ['admin-activity', adminToken], queryFn: () => loadActivity(adminToken), enabled: adminToken.length > 0 && hasPermission('activity.read'), retry: false })

  useEffect(() => {
    if (products.data && !selectedId && !creatingDraft && products.data.items[0]) setSelectedId(products.data.items[0].id)
  }, [products.data, selectedId, creatingDraft])

  useEffect(() => {
    // Keep the active console view (and optional focus entity) in the URL hash so
    // browser back/forward, notifications and command-palette deep links work.
    const syncFromHash = () => {
      const route = readHashRoute()
      setView(route.view)
      setFocusId(route.focus)
    }
    const current = readHashRoute()
    const target = routeHash(current.view, current.focus)
    if (window.location.hash !== target) window.history.replaceState(null, '', target)
    window.addEventListener('hashchange', syncFromHash)
    return () => window.removeEventListener('hashchange', syncFromHash)
  }, [])

  useEffect(() => {
    if (view === 'products' && focusId && products.data?.items.some((item) => item.id === focusId)) {
      setSelectedId(focusId)
    }
  }, [view, focusId, products.data])

  useEffect(() => {
    document.title = `${ADMIN_VIEW_TITLES[view]} · ${BASE_DOCUMENT_TITLE}`
  }, [view])

  useEffect(() => () => { document.title = BASE_DOCUMENT_TITLE }, [])

  function navigateView(next: AdminView, focus = '') {
    runConsoleViewTransition(() => {
      setView(next)
      setFocusId(focus)
      const target = routeHash(next, focus)
      if (window.location.hash !== target) window.location.hash = target
    })
  }

  const pageRef = useRef<HTMLElement>(null)
  useEffect(() => {
    const page = pageRef.current
    if (!page || consoleViewTransitionActive || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
    const animations = [...page.children]
      .filter((node): node is HTMLElement => node instanceof HTMLElement)
      .filter((node) => !node.matches('.delivery-title-row, .admin-view-tabs, .ops-health'))
      .map((node, index) => node.animate(
        [{ opacity: 0, transform: 'translateY(10px)' }, { opacity: 1, transform: 'translateY(0)' }],
        { duration: 320, delay: Math.min(index * 45, 180), easing: 'cubic-bezier(.22, .61, .36, 1)', fill: 'both' },
      ))
    return () => animations.forEach((animation) => animation.cancel())
  }, [view])

  const selectedProduct = products.data?.items.find((item) => item.id === selectedId)
  const codesFocus = view === 'codes' ? focusId : ''
  const activityItems = activity.data?.items ?? []
  const focusedActivity = codesFocus ? activityItems.filter((item) => item.code_id === codesFocus) : activityItems
  const canManageCodes = hasPermission('code.manage')
  const allVisibleSelected = focusedActivity.length > 0 && focusedActivity.every((item) => selectedCodeIds.includes(item.code_id))

  // Selection follows the visible rows: a refreshed list or an active focus
  // filter silently drops codes that are no longer shown, so a bulk action can
  // never touch rows the operator cannot see.
  useEffect(() => {
    const available = new Set(focusedActivity.map((item) => item.code_id))
    setSelectedCodeIds((current) => {
      const next = current.filter((id) => available.has(id))
      return next.length === current.length ? current : next
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps -- focusedActivity is derived from these two sources
  }, [activity.data, codesFocus])

  useEffect(() => {
    if (view !== 'codes') setSelectedCodeIds((current) => (current.length ? [] : current))
  }, [view])

  const loginMutation = useMutation({
    mutationFn: () => operatorLogin(username, password),
    onSuccess: (result) => {
      if ('mfa_required' in result) {
        setMfaChallenge(result)
        setMfaCode('')
        setUseRecoveryCode(false)
        setLoginError('')
        setPassword('')
        return
      }
      completeLogin(result)
    },
    onError: () => setLoginError(''),
  })

  const mfaMutation = useMutation({
    mutationFn: () => operatorLoginMfa(mfaChallenge!.challenge_token, mfaCode),
    onSuccess: (result) => completeLogin(result),
    onError: (mutationError) => {
      if (mutationError instanceof ApiError && (mutationError.code === 'mfa_challenge_invalid' || mutationError.status === 400)) {
        setMfaChallenge(null)
        setMfaCode('')
      }
    },
  })

  // Bulk code actions reuse the single-code contract; the API reports how many
  // codes actually changed and one readable reason per skipped code.
  const bulkMutation = useMutation({
    mutationFn: (input: { action: CodeAction }) => bulkCodeAction(adminToken, selectedCodeIds, input.action),
    onSuccess: async (result, input) => {
      setBulkResult({ action: input.action, updated: result.updated, skipped: result.skipped ?? [] })
      setSelectedCodeIds([])
      if (result.updated > 0) toast.success(`已${bulkActionLabel(input.action)} ${result.updated} 个兑换码。`)
      else toast.error('没有兑换码被修改，请展开跳过原因查看。')
      await queryClient.invalidateQueries({ queryKey: ['admin-activity', adminToken] })
    },
    onError: (error) => toast.error(describeError(error)),
  })

  function toggleCodeSelection(codeId: string) {
    if (selectedCodeIds.includes(codeId)) {
      setSelectedCodeIds(selectedCodeIds.filter((id) => id !== codeId))
      return
    }
    if (selectedCodeIds.length >= 100) {
      toast.error('一次最多批量操作 100 个兑换码。')
      return
    }
    setSelectedCodeIds([...selectedCodeIds, codeId])
  }

  function selectAllCodes(checked: boolean) {
    if (!checked) {
      setSelectedCodeIds([])
      return
    }
    if (focusedActivity.length > 100) toast.error('一次最多批量操作 100 个兑换码，已选中前 100 条。')
    setSelectedCodeIds(focusedActivity.slice(0, 100).map((item) => item.code_id))
  }

  function runBulkAction(action: CodeAction) {
    if (!selectedCodeIds.length || bulkMutation.isPending) return
    if (action !== 'REVOKE') {
      bulkMutation.mutate({ action })
      return
    }
    confirmThen(confirm, {
      title: `撤销选中的 ${selectedCodeIds.length} 个兑换码？`,
      description: '已生成的交付权限会立即失效，买家将无法继续下载。',
      details: ['已兑换的权益会转为已撤销', '跳过原因会在完成后逐条列出'],
      confirmLabel: '撤销',
      tone: 'danger',
    }, () => bulkMutation.mutate({ action }))
  }

  function completeLogin(result: OperatorLoginSuccess) {
    sessionStorage.setItem('nover.operatorToken', result.access_token)
    setAdminToken(result.access_token)
    queryClient.setQueryData(['operator-session', result.access_token], result.session)
    setPassword('')
    setMfaChallenge(null)
    setMfaCode('')
    setUseRecoveryCode(false)
    setLoginError('')
    toast.success(`已登录：${result.session.display_name || result.session.username}`)
  }

  function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setLoginError('')
    loginMutation.mutate()
  }

  function submitMfaCode(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const code = mfaCode.trim()
    if (!code) {
      setLoginError('请输入身份验证器验证码或恢复码。')
      return
    }
    if (!useRecoveryCode && !/^\d{6}$/.test(code)) {
      setLoginError('动态验证码是 6 位数字；如果身份验证器不可用，请切换到恢复码输入。')
      return
    }
    setLoginError('')
    mfaMutation.mutate()
  }

  function cancelMfaChallenge() {
    setMfaChallenge(null)
    setMfaCode('')
    setUseRecoveryCode(false)
    setLoginError('')
  }

  async function disconnect() {
    if (adminToken) await revokeOperatorSession(adminToken).catch(() => undefined)
    sessionStorage.removeItem('nover.operatorToken')
    setAdminToken('')
    setPassword('')
    setMfaChallenge(null)
    setMfaCode('')
    setUseRecoveryCode(false)
    setSelectedId('')
    setCreatingDraft(false)
    setCreatedCodes([])
    queryClient.removeQueries({ queryKey: ['operator-session', adminToken] })
  }

  function selectProduct(productId: string) {
    setSelectedId(productId)
    setCreatingDraft(false)
    setCreatedCodes([])
    // 深链焦点只在首次定位时生效；用户手动切换商品后清掉，避免保存后刷新又跳回。
    if (focusId) {
      setFocusId('')
      if (view === 'products') window.history.replaceState(null, '', routeHash('products', ''))
    }
  }

  function startDraft() {
    navigateView('products')
    setSelectedId('')
    setCreatingDraft(true)
    setCreatedCodes([])
  }

  if (adminToken && session.isLoading) {
    return <section className="admin-lock surface-panel"><div className="tool-icon"><LockKeyhole size={19} /></div><span className="section-kicker">OPERATOR SESSION</span><h1 className="page-title">正在验证会话</h1><p>正在读取账号、空间和角色权限。</p></section>
  }

  if (!adminToken || session.isError || products.isError) {
    const authError = loginError
      || (mfaMutation.isError ? describeError(mfaMutation.error) : '')
      || loginMutation.error?.message
      || session.error?.message
      || products.error?.message
      || ''
    return (
      <section className="admin-lock surface-panel">
        <div className="tool-icon">{mfaChallenge ? <ShieldCheck size={19} /> : <LockKeyhole size={19} />}</div>
        <span className="section-kicker">{mfaChallenge ? 'TWO-FACTOR VERIFICATION' : 'OPERATOR WORKSPACE'}</span>
        <h1 className="page-title">{mfaChallenge ? '两步验证' : '运营工作台'}</h1>
        <p>{mfaChallenge ? '账号密码已验证。请输入身份验证器中的动态验证码完成登录。' : '使用运营账号登录，管理商品、交付文件和兑换凭证。'}</p>
        {mfaChallenge ? <form className="stack-form login-mfa-form" onSubmit={submitMfaCode}>
          <label htmlFor="operator-mfa-code">{useRecoveryCode ? '恢复码' : '动态验证码'}</label>
          <input
            id="operator-mfa-code"
            value={mfaCode}
            onChange={(event) => { setMfaCode(event.target.value); setLoginError('') }}
            autoComplete="one-time-code"
            inputMode={useRecoveryCode ? 'text' : 'numeric'}
            maxLength={useRecoveryCode ? 64 : 6}
            placeholder={useRecoveryCode ? 'XXXX-XXXX-XXXX' : '6 位数字'}
            autoFocus
            required
          />
          <p className="field-note">{useRecoveryCode ? '恢复码格式为 XXXX-XXXX-XXXX，可保留连字符。每个恢复码只能使用一次。' : '动态验证码每 30 秒更新一次。身份验证器不可用时，可切换为恢复码。'}</p>
          {authError && <StatusMessage>{authError}</StatusMessage>}
          <div className="login-mfa-actions">
            <button className="button button-primary" type="submit" disabled={mfaMutation.isPending}><ShieldCheck size={16} />{mfaMutation.isPending ? '验证中…' : '验证并进入'}</button>
            <button className="button button-secondary" type="button" onClick={cancelMfaChallenge}>返回重新登录</button>
          </div>
          <button className="text-icon-button login-mfa-switch" type="button" onClick={() => { setUseRecoveryCode((current) => !current); setMfaCode(''); setLoginError('') }}>{useRecoveryCode ? '改用动态验证码' : '使用恢复码'}</button>
        </form> : <form className="stack-form" onSubmit={connect}>
          <label htmlFor="operator-username">账号</label>
          <input id="operator-username" autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} required />
          <label htmlFor="operator-password">密码</label>
          <input id="operator-password" type="password" autoComplete="current-password" value={password} onChange={(event) => setPassword(event.target.value)} required />
          {(session.isError || products.isError || loginMutation.isError) && <StatusMessage>{authError || '登录状态已失效，请重新登录。'}</StatusMessage>}
          <button className="button button-primary" type="submit" disabled={loginMutation.isPending}><LockKeyhole size={16} />{loginMutation.isPending ? '登录中…' : '进入工作台'}</button>
        </form>}
      </section>
    )
  }

  const readOnlyApplicant = session.data?.membership_status === 'PENDING'

  if (readOnlyApplicant) {
    const applicant = session.data!
    return <section className="admin-lock applicant-status-view surface-panel">
      <div className="tool-icon"><UserCheck size={19} /></div>
      <span className="section-kicker">APPLICATION STATUS</span>
      <h1 className="page-title">申请状态</h1>
      <p>账号已创建，但当前仍在审核中。审核完成前只能查看账号和申请信息，商品、文件与兑换码操作暂不可用。</p>
      <div className="applicant-status-card"><span>当前账号</span><strong>{applicant.username}</strong><small>{applicant.tenant_name}</small><span>申请状态</span><strong>{applicationStatusLabel(applicant.application_status)}</strong><small>审核通过后请重新登录以刷新权限。</small></div>
      <button className="button button-secondary" type="button" onClick={() => void disconnect()}><LockKeyhole size={16} />退出账号</button>
    </section>
  }

  async function reloadProducts() {
    await queryClient.invalidateQueries({ queryKey: ['admin-products', adminToken] })
  }

  async function reloadActivity() {
    await queryClient.invalidateQueries({ queryKey: ['admin-activity', adminToken] })
  }

  function handleError(error: Error) {
    toast.error(error.message)
  }

  return (
    <section className="admin-page" ref={pageRef}>
      <div className="delivery-title-row">
        <div>
          <div className="eyebrow"><span className="eyebrow-line" /> OPERATOR CONSOLE</div>
          <h1 className="page-title">运营工作台</h1>
        </div>
        <div className="operator-session"><div><span>{session.data?.username} · 当前空间</span><strong>{session.data?.tenant_name} · {roleLabel(session.data?.role)}</strong></div><CommandPalette token={adminToken} can={hasPermission} onNavigate={(next, focus) => navigateView(next as AdminView, focus)} /><NotificationBell token={adminToken} onNavigate={navigateView} /><button className="icon-button" title="退出运营账号" aria-label="退出运营账号" onClick={() => void disconnect()}><LockKeyhole size={18} aria-hidden="true" /></button></div>
      </div>

      <OpsHealthStrip token={adminToken} can={hasPermission} onNavigate={(next) => navigateView(next as AdminView)} />

      <nav className="admin-view-tabs" aria-label="运营功能">
        <span className="admin-nav-label">运营</span>
        <button className={view === 'overview' ? 'is-active' : ''} aria-current={view === 'overview' ? 'page' : undefined} onClick={() => navigateView('overview')}><LayoutDashboard size={16} aria-hidden="true" />数据总览</button>
        {hasPermission('product.write') && <button className={view === 'products' ? 'is-active' : ''} aria-current={view === 'products' ? 'page' : undefined} onClick={() => navigateView('products')}><PackagePlus size={16} aria-hidden="true" />商品创建</button>}
        {hasPermission('code.issue') && <button className={view === 'codes' ? 'is-active' : ''} aria-current={view === 'codes' ? 'page' : undefined} onClick={() => navigateView('codes')}><TicketCheck size={16} aria-hidden="true" />兑换码管理</button>}
        {hasPermission('activity.read') && <button className={view === 'downloads' ? 'is-active' : ''} aria-current={view === 'downloads' ? 'page' : undefined} {...viewPreloadProps('downloads')} onClick={() => navigateView('downloads')}><Download size={16} aria-hidden="true" />下载追踪</button>}
        {hasPermission('support.read') && <button className={view === 'support' ? 'is-active' : ''} aria-current={view === 'support' ? 'page' : undefined} {...viewPreloadProps('support')} onClick={() => navigateView('support')}><LifeBuoy size={16} aria-hidden="true" />售后工单</button>}
        <span className="admin-nav-label">组织</span>
        {hasPermission('application.read') && <button className={view === 'applications' ? 'is-active' : ''} aria-current={view === 'applications' ? 'page' : undefined} onClick={() => navigateView('applications')}><UsersRound size={16} aria-hidden="true" />成员申请</button>}
        {hasPermission('member.read') && <button className={view === 'members' ? 'is-active' : ''} aria-current={view === 'members' ? 'page' : undefined} {...viewPreloadProps('members')} onClick={() => navigateView('members')}><ShieldCheck size={16} aria-hidden="true" />成员与权限</button>}
        <span className="admin-nav-label">系统</span>
        {hasPermission('settings.read') && <button className={view === 'settings' ? 'is-active' : ''} aria-current={view === 'settings' ? 'page' : undefined} onClick={() => navigateView('settings')}><Settings2 size={16} aria-hidden="true" />部署设置</button>}
        {hasPermission('webhook.read') && <button className={view === 'webhooks' ? 'is-active' : ''} aria-current={view === 'webhooks' ? 'page' : undefined} {...viewPreloadProps('webhooks')} onClick={() => navigateView('webhooks')}><Send size={16} aria-hidden="true" />出站 Webhook</button>}
        {hasPermission('audit.read') && <button className={view === 'audit' ? 'is-active' : ''} aria-current={view === 'audit' ? 'page' : undefined} {...viewPreloadProps('audit')} onClick={() => navigateView('audit')}><ScrollText size={16} aria-hidden="true" />审计日志</button>}
        <button className={view === 'account' ? 'is-active' : ''} aria-current={view === 'account' ? 'page' : undefined} {...viewPreloadProps('account')} onClick={() => navigateView('account')}><UserCog size={16} aria-hidden="true" />账户与安全</button>
        <div className="admin-nav-context"><Building2 size={15} aria-hidden="true" /><div><strong>身份与 RBAC 已启用</strong><span>商品与交付按当前空间隔离</span></div></div>
      </nav>

      <Suspense fallback={<AdminViewSkeleton />}>
      {view === 'overview' && <AdminOverview token={adminToken} products={products.data?.items ?? []} summary={activity.data?.summary} loading={products.isLoading || activity.isLoading} />}

      {view === 'products' && <><ProductPublishWizard token={adminToken} product={creatingDraft ? undefined : selectedProduct} isCreating={creatingDraft} />

      <section className="product-studio product-wizard-target" id="product-content">
        <div className="product-studio-heading">
          <div className="admin-section-heading"><div className="tool-icon tool-icon--green"><PackagePlus size={18} /></div><div><span className="section-kicker">STEP 01 · CONTENT</span><h2>商品内容与实时预览</h2></div></div>
          <a className="studio-model-note" href={`${import.meta.env.VITE_STOREFRONT_URL || 'http://localhost:45173'}/spaces/${session.data?.tenant_slug}`} target="_blank" rel="noreferrer"><span className="tiny-status-dot" />打开当前空间的公开商品页 ↗</a>
        </div>
        <div className="product-studio-layout">
          <aside className="product-studio-sidebar">
            <button className="button button-secondary studio-new-button" type="button" onClick={startDraft}><Plus size={15} />新建商品草稿</button>
            <div className="product-picker-head"><span>商品</span><button className="text-icon-button" onClick={() => void reloadProducts()} title="刷新商品"><RefreshCw size={14} />刷新</button></div>
            {products.isLoading ? <SkeletonLines lines={4} label="正在读取商品列表" /> : products.data?.items.length ? (
              <div className="product-picker">
                {products.data.items.map((item) => <button type="button" key={item.id} className={`product-option ${selectedId === item.id && !creatingDraft ? 'is-selected' : ''}`} onClick={() => selectProduct(item.id)}><span>{item.name}</span><span className={`product-option-status product-option-status--${item.status.toLowerCase()}`}>{productStatusLabel(item.status)}</span></button>)}
              </div>
            ) : <div className="empty-state">创建第一个商品以开始交付。</div>}
          </aside>
          <ProductEditor
            key={creatingDraft ? 'new-product' : selectedProduct?.id ?? 'empty-product'}
            token={adminToken}
            product={creatingDraft ? undefined : selectedProduct}
            isCreating={creatingDraft}
            onSaved={async (product) => { selectProduct(product.id); await reloadProducts() }}
            onNotice={(message) => toast.success(message)}
            onError={handleError}
          />
        </div>
      </section>

      <div className="admin-grid admin-tools-grid product-workflow-tools">

        <section className="admin-section product-wizard-target" id="product-images">
          <div className="admin-section-heading"><div className="tool-icon tool-icon--amber"><ImagePlus size={18} /></div><div><span className="section-kicker">STEP 02 · VISUALS</span><h2>商品效果图片</h2></div></div>
          <ProductImageManager key={selectedId} token={adminToken} productId={selectedId} productName={selectedProduct?.name ?? ''} productStatus={selectedProduct?.status} onUpdated={async () => { toast.success('商品效果图片已更新。'); await reloadProducts() }} onError={handleError} />
        </section>

        <div className="version-delivery-grid">
          <section className="admin-section release-management-section product-wizard-target" id="product-versions">
            <div className="admin-section-heading"><div className="tool-icon tool-icon--blue"><GitBranch size={18} /></div><div><span className="section-kicker">STEP 03 · VERSION</span><h2>版本与更新说明</h2></div></div>
            <ReleaseManager token={adminToken} product={selectedProduct} onNotice={(message) => toast.success(message)} onError={handleError} />
          </section>

          <section className="admin-section product-wizard-target" id="product-assets">
            <div className="admin-section-heading"><div className="tool-icon tool-icon--blue"><FileUp size={18} /></div><div><span className="section-kicker">STEP 04 · DELIVERY</span><h2>上传版本交付文件</h2></div></div>
            <AssetUpload key={selectedId} token={adminToken} productId={selectedId} enabled={selectedProduct?.status !== 'ARCHIVED'} onUploaded={async () => { toast.success('文件已绑定版本并记录校验值。'); await reloadProducts() }} onError={handleError} />
          </section>
        </div>

        <section className="admin-section publish-product-section product-wizard-target" id="product-publish">
          <div className="admin-section-heading"><div className="tool-icon tool-icon--green"><Send size={18} /></div><div><span className="section-kicker">STEP 05 · PUBLISH</span><h2>发布商品与版本</h2></div></div>
          <ProductPublishControl token={adminToken} product={selectedProduct} onPublished={async () => { toast.success(`「${selectedProduct?.name ?? '商品'}」已发布；现在可以发布已上传文件的版本。`); await reloadProducts() }} onError={handleError} />
        </section>

      </div></>}

      {view === 'codes' && <div className="code-management-layout">
        <section className="admin-section code-issuer-panel">
          <div className="admin-section-heading"><div className="tool-icon tool-icon--amber"><TicketCheck size={18} /></div><div><span className="section-kicker">CODE BINDING</span><h2>生成并绑定兑换码</h2></div></div>
          <label className="code-product-select"><span>绑定商品</span><select value={selectedId} onChange={(event) => selectProduct(event.target.value)}>{products.data?.items.map((item) => <option key={item.id} value={item.id}>{item.name} · {productStatusLabel(item.status)}</option>)}</select></label>
          <CodeIssuer key={selectedId} token={adminToken} productId={selectedId} productName={selectedProduct?.name ?? ''} productStatus={selectedProduct?.status} codes={createdCodes} onIssued={(codes) => { setCreatedCodes(codes); toast.success(`已为「${selectedProduct?.name ?? '当前商品'}」签发 ${codes.length} 个兑换码，请立即复制保存。`) }} onError={handleError} />
        </section>
      <section className="activity-section code-activity-section">
        <div className="admin-section-heading"><div className="tool-icon"><TicketCheck size={18} /></div><div><span className="section-kicker">RECENT DELIVERIES</span><h2>兑换与下载记录</h2></div><button className="text-icon-button activity-refresh" title="刷新记录" onClick={() => void reloadActivity()}><RefreshCw size={14} />刷新</button></div>
        {codesFocus && <div className="activity-focus-chip"><span>仅看兑换码 <code>{codesFocus}</code></span><button type="button" onClick={() => navigateView('codes')}>清除筛选</button></div>}
        {activity.isError && <StatusMessage>{activity.error.message}</StatusMessage>}
        {canManageCodes && <div className="activity-bulk-toolbar">
          <label className="activity-bulk-select-all">
            <input type="checkbox" checked={allVisibleSelected} disabled={!focusedActivity.length || bulkMutation.isPending} onChange={(event) => selectAllCodes(event.target.checked)} />
            <span>全选当前列表（{focusedActivity.length}）</span>
          </label>
          <span className="activity-bulk-count">{selectedCodeIds.length ? `已选 ${selectedCodeIds.length} 个` : '勾选记录后可批量暂停、恢复或撤销'}</span>
        </div>}
        {canManageCodes && selectedCodeIds.length > 0 && <div className="activity-bulk-bar" role="group" aria-label="兑换码批量操作">
          <div className="activity-bulk-summary">
            <strong>{bulkMutation.isPending ? '正在批量处理…' : `已选 ${selectedCodeIds.length} 个兑换码`}</strong>
            <span>只影响当前空间；不满足条件或无需变更的兑换码会被跳过，并逐条说明原因。</span>
          </div>
          <div className="activity-bulk-actions">
            <button className="button button-secondary button-small" type="button" disabled={bulkMutation.isPending} onClick={() => runBulkAction('SUSPEND')}><Pause size={14} aria-hidden="true" />暂停</button>
            <button className="button button-secondary button-small" type="button" disabled={bulkMutation.isPending} onClick={() => runBulkAction('RESUME')}><RotateCcw size={14} aria-hidden="true" />恢复</button>
            <button className="button button-secondary button-small activity-bulk-danger" type="button" disabled={bulkMutation.isPending} onClick={() => runBulkAction('REVOKE')}><Ban size={14} aria-hidden="true" />撤销</button>
            <button className="text-icon-button" type="button" disabled={bulkMutation.isPending} onClick={() => setSelectedCodeIds([])}><X size={14} aria-hidden="true" />清除选择</button>
          </div>
        </div>}
        {bulkResult && <div className="activity-bulk-result" role="status">
          <div className="activity-bulk-result-head">
            <strong>成功 {bulkResult.updated} / 跳过 {bulkResult.skipped.length}</strong>
            <span>{bulkActionLabel(bulkResult.action)}结果已写审计；列表已刷新。</span>
            <button className="text-icon-button" type="button" onClick={() => setBulkResult(null)}><X size={14} aria-hidden="true" />关闭</button>
          </div>
          {bulkResult.skipped.length > 0 ? <details className="activity-bulk-skips">
            <summary>展开 {bulkResult.skipped.length} 条跳过原因</summary>
            <ul className="activity-bulk-skip-list">
              {bulkResult.skipped.map((skip) => <li key={skip.code_id}>
                <code>{skip.code ? `•••• ${skip.code}` : '未知兑换码'}</code>
                {skip.code_status && <span className={`status-pill status-pill--${skip.code_status.toLowerCase()}`}>{statusLabel(skip.code_status)}</span>}
                <em>{bulkSkipReason(bulkResult.action, skip)}</em>
              </li>)}
            </ul>
          </details> : <p className="activity-bulk-note">选中的兑换码都已更新。</p>}
        </div>}
        {activity.isLoading ? <div className="empty-state">正在读取记录…</div> : focusedActivity.length ? (
          <div className="activity-list">
            {focusedActivity.map((item) => <ActivityRow key={item.code_id} item={item} token={adminToken} canManage={canManageCodes} selectable={canManageCodes} checked={selectedCodeIds.includes(item.code_id)} onToggle={toggleCodeSelection} onChanged={async (message) => { toast.success(message); await reloadActivity() }} onError={handleError} />)}
          </div>
        ) : <div className="empty-state">{codesFocus ? '没有找到该兑换码的记录；可能已超出最近记录范围。' : '签发兑换码后，记录会显示在这里。'}</div>}
      </section></div>}
      {view === 'applications' && <ApplicationsView token={adminToken} canReview={hasPermission('application.review')} />}
      {view === 'downloads' && (hasPermission('activity.read') ? <DownloadTraceView token={adminToken} /> : <PermissionNotice title="下载追踪" description="当前角色没有活动读取权限（activity.read）。请联系空间所有者或管理员分配权限后再查看。" />)}
      {view === 'support' && (hasPermission('support.read') ? <SupportView token={adminToken} canManage={hasPermission('support.manage')} initialTicketId={focusId} /> : <PermissionNotice title="售后工单" description="当前角色没有工单读取权限（support.read）。请联系空间所有者或管理员分配权限后再查看。" />)}
      {view === 'members' && (hasPermission('member.read') ? <MembersAdminView token={adminToken} session={session.data!} canManage={hasPermission('member.manage')} /> : <PermissionNotice title="成员与权限" description="当前角色没有成员读取权限（member.read）。请联系空间所有者或管理员分配权限后再查看。" />)}
      {view === 'settings' && <PlatformSettingsView token={adminToken} canManage={hasPermission('settings.manage')} />}
      {view === 'webhooks' && (hasPermission('webhook.read') ? <WebhooksView token={adminToken} canManage={hasPermission('webhook.manage')} initialEndpointId={focusId} /> : <PermissionNotice title="出站 Webhook" description="当前角色没有 Webhook 权限（webhook.read）。请联系空间所有者或管理员分配权限后再查看。" />)}
      {view === 'account' && <AccountView token={adminToken} />}
      {view === 'audit' && (hasPermission('audit.read') ? <AuditView token={adminToken} initialResourceId={focusId} /> : <PermissionNotice title="审计日志" description="当前角色没有审计日志权限（audit.read）。请联系空间所有者或管理员分配权限后再查看。" />)}
      </Suspense>
    </section>
  )
}

function AdminViewSkeleton() {
  return <section className="admin-view-skeleton" aria-busy="true">
    <span className="sr-only" role="status">正在打开运营视图…</span>
    <SkeletonRows rows={6} columns={4} label="正在打开运营视图…" />
  </section>
}

function ApplicationsView({ token, canReview }: { token: string; canReview: boolean }) {
  const queryClient = useQueryClient()
  const applications = useQuery({ queryKey: ['join-applications', token], queryFn: () => loadJoinApplications(token), retry: false })
  const mutation = useMutation({
    mutationFn: ({ id, action }: { id: string; action: 'REVIEW' | 'APPROVE' | 'REJECT' }) => reviewJoinApplication(token, id, action),
    onSuccess: async () => { await queryClient.invalidateQueries({ queryKey: ['join-applications', token] }) },
  })
  const items = applications.data?.items ?? []
  const pending = items.filter((item) => item.status === 'PENDING' || item.status === 'REVIEWING').length
  return <section className="applications-view">
    <div className="overview-heading"><div><span className="section-kicker">ACCESS REQUESTS</span><h2>成员与租户申请</h2></div><span>{pending} 项待处理</span></div>
    <div className="application-policy-banner"><ShieldCheck size={19} /><div><strong>待审只读，通过后激活商品权限</strong><span>{canReview ? '申请会先创建隔离租户和只读账号；管理员通过后，成员关系切换为 OWNER 并开放商品、文件与兑换码操作。' : '当前角色拥有申请只读权限，审核操作由平台所有者完成。'}</span></div></div>
    {applications.isError && <StatusMessage>{applications.error.message}</StatusMessage>}
    {mutation.isError && <StatusMessage>{mutation.error.message}</StatusMessage>}
    {applications.isLoading ? <div className="empty-state">正在读取申请…</div> : items.length ? <div className="application-list">{items.map((item) => <ApplicationRow key={item.id} item={item} busy={mutation.isPending} canReview={canReview} onAction={(action) => mutation.mutate({ id: item.id, action })} />)}</div> : <div className="application-empty"><UsersRound size={24} /><strong>暂无加入申请</strong><span>公开申请提交后会显示在这里。</span></div>}
  </section>
}

function ApplicationRow({ item, busy, canReview, onAction }: { item: JoinApplication; busy: boolean; canReview: boolean; onAction: (action: 'REVIEW' | 'APPROVE' | 'REJECT') => void }) {
  const statusText = { PENDING: '待审核', REVIEWING: '审核中', APPROVED: '资格通过', REJECTED: '已拒绝' }[item.status]
  return <article className="application-row">
    <div className="application-identity"><span className="application-avatar">{item.organization_name.slice(0, 1).toUpperCase()}</span><div><strong>{item.organization_name}</strong><span>{item.contact_name} · {item.email}</span></div></div>
    <div className="application-request"><span>期望账号</span><code>{item.desired_username}</code><p>{item.use_case}</p></div>
    <div className="application-meta"><span className={`status-pill application-status--${item.status.toLowerCase()}`}>{statusText}</span><small>{new Date(item.created_at).toLocaleString('zh-CN')}</small></div>
    <div className="application-actions">
      {canReview && item.status === 'PENDING' && <button className="button button-secondary" type="button" disabled={busy} onClick={() => onAction('REVIEW')}><Eye size={15} />进入审核</button>}
      {canReview && (item.status === 'PENDING' || item.status === 'REVIEWING') && <button className="icon-button icon-button--small" type="button" title="通过资格审核" aria-label="通过资格审核" disabled={busy} onClick={() => onAction('APPROVE')}><UserCheck size={15} aria-hidden="true" /></button>}
      {canReview && (item.status === 'PENDING' || item.status === 'REVIEWING') && <button className="icon-button icon-button--small icon-button--danger" type="button" title="拒绝申请" aria-label="拒绝申请" disabled={busy} onClick={() => onAction('REJECT')}><X size={15} aria-hidden="true" /></button>}
    </div>
  </article>
}

function PermissionNotice({ title, description }: { title: string; description: string }) {
  return <section className="admin-section permission-notice">
    <div className="tool-icon tool-icon--amber"><ShieldCheck size={18} /></div>
    <div><span className="section-kicker">PERMISSION REQUIRED</span><h2>{title}</h2><StatusMessage kind="info">{description}</StatusMessage></div>
  </section>
}

function PlatformSettingsView({ token, canManage }: { token: string; canManage: boolean }) {
  const settings = useQuery({ queryKey: ['platform-settings', token], queryFn: () => loadPlatformSettings(token), retry: false })
  const [draft, setDraft] = useState<Omit<PlatformSettings, 'updated_at'> | null>(null)
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (settings.data) {
      const { updated_at: _, ...nextDraft } = settings.data
      setDraft(nextDraft)
    }
  }, [settings.data])
  const mutation = useMutation({ mutationFn: () => savePlatformSettings(token, draft!), onSuccess: (result) => { const { updated_at: _, ...nextDraft } = result; setDraft(nextDraft) } })
  if (settings.isError) return <StatusMessage>{settings.error.message}</StatusMessage>
  if (settings.isLoading || !draft) return <div className="empty-state">正在读取部署设置…</div>
  const envSnippet = `STOREFRONT_URL=${draft.storefront_url}\nCONSOLE_URL=${draft.console_url}\nOPERATOR_WEB_PATH=${draft.operator_web_path}\nOPERATOR_API_PATH=${draft.operator_api_path}\nALLOWED_ORIGINS=${draft.storefront_url},${draft.console_url}`
  async function copyConfig() {
    await navigator.clipboard.writeText(envSnippet)
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1500)
  }
  return <section className="platform-settings-view">
    <div className="overview-heading"><div><span className="section-kicker">DEPLOYMENT CONTROL</span><h2>前后端与路由设置</h2></div><span>保存规划 · 部署时生效</span></div>
    <SystemStatusCard token={token} />
    <div className="settings-grid">
      <form className="admin-section settings-form stack-form" onSubmit={(event) => { event.preventDefault(); if (canManage) mutation.mutate() }}>
        <div className="admin-section-heading"><div className="tool-icon"><ServerCog size={18} /></div><div><span className="section-kicker">ORIGINS</span><h2>服务地址</h2></div></div>
        <label>部署模式<select value={draft.deployment_mode} disabled={!canManage} onChange={(event) => setDraft({ ...draft, deployment_mode: event.target.value as PlatformSettings['deployment_mode'] })}><option value="COLOCATED">同源部署</option><option value="SPLIT_ORIGIN">前端与 API 分端口/域名</option><option value="SPLIT_APPS">用户端与控制台独立构建</option></select></label>
        <label>用户端地址<input type="url" value={draft.storefront_url} disabled={!canManage} onChange={(event) => setDraft({ ...draft, storefront_url: event.target.value })} required /></label>
        <label>控制台地址<input type="url" value={draft.console_url} disabled={!canManage} onChange={(event) => setDraft({ ...draft, console_url: event.target.value })} required /></label>
        <label>API 地址<input type="url" value={draft.api_base_url} disabled={!canManage} onChange={(event) => setDraft({ ...draft, api_base_url: event.target.value })} required /></label>
        <div className="settings-path-grid"><label>控制台路由<input value={draft.operator_web_path} disabled={!canManage} onChange={(event) => setDraft({ ...draft, operator_web_path: event.target.value.toLowerCase() })} pattern="/[a-z0-9][a-z0-9_\-]{3,63}" required /></label><label>运营 API 段<input value={draft.operator_api_path} disabled={!canManage} onChange={(event) => setDraft({ ...draft, operator_api_path: event.target.value.toLowerCase() })} pattern="[a-z0-9][a-z0-9_\-]{3,63}" required /></label></div>
        {mutation.isError && <StatusMessage>{mutation.error.message}</StatusMessage>}
        {mutation.isSuccess && <StatusMessage kind="success">设置规划已保存。重新构建 Web/API 后应用新路由。</StatusMessage>}
        {canManage ? <button className="button button-primary" type="submit" disabled={mutation.isPending}><Save size={15} />{mutation.isPending ? '保存中…' : '保存部署规划'}</button> : <StatusMessage kind="success">当前平台角色拥有只读访问。</StatusMessage>}
      </form>
      <aside className="settings-deployment-panel">
        <div className="tool-icon tool-icon--blue"><ShieldCheck size={18} /></div><span className="section-kicker">APPLY CONFIGURATION</span><h3>部署配置</h3><p>运行路由由构建参数和 API 启动环境决定。数据库保存的是目标配置，不会在请求处理中动态改写路由。</p>
        <pre>{envSnippet}</pre>
        <button className="button button-secondary" type="button" onClick={() => void copyConfig()}><Copy size={15} />{copied ? '已复制' : '复制环境变量'}</button>
        <div className="settings-security-note"><ShieldCheck size={16} /><span>非标路径只降低随机扫描噪声，身份认证、RBAC、限流和审计仍是访问边界。</span></div>
      </aside>
    </div>
  </section>
}

function formatAppVersion(version: string) {
  if (!version) return '未知'
  if (version === 'dev') return 'dev'
  return version.startsWith('v') ? version : `v${version}`
}

function formatUptime(seconds: number) {
  const total = Math.max(0, Math.floor(seconds))
  const days = Math.floor(total / 86400)
  const hours = Math.floor((total % 86400) / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  if (days > 0) return `${days} 天 ${hours} 小时`
  if (hours > 0) return `${hours} 小时 ${minutes} 分钟`
  if (minutes > 0) return `${minutes} 分钟`
  return `${total} 秒`
}

function formatLatency(latencyMs: number) {
  return `${latencyMs.toFixed(1)} ms`
}

// 存储用量：后端给字节数，这里只做 B/KB/MB/GB 换算；非有限值（旧版 API 未返回）按 0 处理。
function formatStorageBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let value = bytes
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  return unit === 0 ? `${Math.round(value)} B` : `${value.toFixed(1)} ${units[unit]}`
}

function formatUsagePercent(percent: number) {
  if (!Number.isFinite(percent) || percent <= 0) return '0%'
  if (percent < 10) return `${percent.toFixed(1)}%`
  return `${Math.round(percent)}%`
}

// 私有存储卡：可写性 + 用量（已用大小、软配额、占比）。
// 软配额只是提示阈值：超限显示 warn 与只读警告，不会阻断上传；
// soft_limit_bytes=0 表示未设软配额，此时不画用量条也不报错。
function StorageUsageFact({ storage }: { storage: SystemStatus['storage'] }) {
  const hasSoftLimit = Number.isFinite(storage.soft_limit_bytes) && storage.soft_limit_bytes > 0
  const overSoftLimit = Boolean(storage.over_soft_limit)
  const percent = hasSoftLimit && Number.isFinite(storage.usage_ratio) ? Math.max(0, storage.usage_ratio * 100) : 0
  const state = !storage.writable || overSoftLimit ? 'system-status-fact--warn' : 'system-status-fact--ok'
  return <article className={`system-status-fact ${state}`}>
    <span><HardDrive size={13} aria-hidden="true" />私有存储</span>
    <strong>{formatStorageBytes(storage.used_bytes)} 已用</strong>
    <small>{hasSoftLimit ? `软配额 ${formatStorageBytes(storage.soft_limit_bytes)} · 已用 ${formatUsagePercent(percent)}` : '未设软配额'}</small>
    {hasSoftLimit && <div className="system-status-usage" role="img" aria-label={`存储已用 ${formatUsagePercent(percent)}，软配额 ${formatStorageBytes(storage.soft_limit_bytes)}`}>
      <i className={overSoftLimit ? 'system-status-usage-fill is-over' : 'system-status-usage-fill'} style={{ width: `${Math.min(100, Math.max(1, percent))}%` }} />
    </div>}
    <small>{storage.writable ? '可写入' : '不可写'} · 资产 {formatStorageBytes(storage.asset_bytes)} · 附件 {formatStorageBytes(storage.attachment_bytes)}</small>
    {overSoftLimit && <small className="system-status-usage-warn">已超出软配额：只读警告，不会阻断上传</small>}
    {storage.storage_error && <small className="system-status-usage-warn">用量统计暂时读不到，上面的 0 B 不代表真实占用</small>}
    <small className="system-status-fact-path" title={storage.path}>{storage.path || '未配置存储路径'}</small>
  </article>
}

function SystemStatusCard({ token }: { token: string }) {
  // 运行中 API 的状态：版本、数据库就绪与延迟、迁移计划、私有存储可写性。
  const status = useQuery({ queryKey: ['system-status', token], queryFn: () => loadSystemStatus(token), retry: false, refetchInterval: 60_000 })
  // 部署设置页本身已由 settings.read 保护；若接口仍判定权限不足，整卡隐藏而不是报错。
  const permissionDenied = status.error instanceof ApiError && (status.error.status === 403 || status.error.code === 'operator_permission_required')
  if (permissionDenied) return null
  const data: SystemStatus | undefined = status.data
  return <section className="admin-section system-status-card" aria-labelledby="system-status-heading">
    <div className="admin-section-heading">
      <div className="tool-icon tool-icon--blue"><ServerCog size={18} /></div>
      <div><span className="section-kicker">RUNTIME &amp; STORAGE</span><h2 id="system-status-heading">系统状态</h2></div>
      <button className="text-icon-button system-status-refresh" type="button" title="刷新系统状态" onClick={() => void status.refetch()} disabled={status.isFetching}><RefreshCw size={14} />{status.isFetching ? '刷新中…' : '刷新'}</button>
    </div>
    {status.isError && <StatusMessage>{describeError(status.error)}</StatusMessage>}
    {!status.isError && (status.isLoading || !data) && <SkeletonLines lines={3} label="正在读取系统状态" />}
    {!status.isError && data && <>
      {data.database.migrations.pending > 0 && <div className="system-status-alert" role="alert">
        <AlertTriangle size={18} aria-hidden="true" />
        <div><strong>有 {data.database.migrations.pending} 个待应用迁移</strong><span>重启 API 会在启动时自动应用迁移；也可以在服务器执行 migrate 命令后再刷新本页。升级完成前旧版本可能无法读取新 schema。</span></div>
      </div>}
      <div className="system-status-facts">
        <article className="system-status-fact">
          <span><ServerCog size={13} aria-hidden="true" />应用版本</span>
          <strong>{formatAppVersion(data.app.version)}</strong>
          <small>commit {data.app.commit || 'unknown'} · {data.app.environment || 'unknown'}</small>
        </article>
        <article className="system-status-fact">
          <span><Clock3 size={13} aria-hidden="true" />运行时长</span>
          <strong>{formatUptime(data.app.uptime_seconds)}</strong>
          <small>{data.app.built_at && data.app.built_at !== 'unknown' ? `构建于 ${data.app.built_at}` : '构建时间未注入'}</small>
        </article>
        <article className={`system-status-fact ${data.database.ready ? 'system-status-fact--ok' : 'system-status-fact--warn'}`}>
          <span><Database size={13} aria-hidden="true" />数据库</span>
          <strong>{data.database.ready ? '连接就绪' : '连接异常'}</strong>
          <small>{formatLatency(data.database.latency_ms)} 响应 · 结构{data.database.schema_ready ? '就绪' : '未就绪'}</small>
        </article>
        <article className={`system-status-fact ${data.database.migrations.pending > 0 ? 'system-status-fact--warn' : ''}`}>
          <span><GitBranch size={13} aria-hidden="true" />迁移</span>
          <strong>{data.database.migrations.applied} 个已应用</strong>
          <small>待应用 {data.database.migrations.pending} · 最新 {data.database.migrations.latest || '—'}</small>
        </article>
        <StorageUsageFact storage={data.storage} />
      </div>
      <p className="system-status-note">状态每 60 秒自动刷新；版本与迁移信息来自运行中的 API 构建，可能与页面静态资源版本不同步。</p>
    </>}
  </section>
}

function AdminOverview({ token, products, summary, loading }: { token: string; products: Product[]; summary?: AdminActivitySummary; loading: boolean }) {
  const activeProducts = products.filter((item) => item.status === 'ACTIVE').length
  const redeemed = summary?.redeemed_codes ?? 0
  const totalCodes = summary?.total_codes ?? 0
  const downloadEvents = summary?.download_events ?? 0
  const productRows = products.map((product) => {
    const row = summary?.products.find((item) => item.product_id === product.id)
    return { product, codes: row?.codes ?? 0, redeemed: row?.redeemed ?? 0, downloads: row?.download_events ?? 0 }
  })
  const maxCodes = Math.max(1, ...productRows.map((row) => row.codes))
  return <section className="admin-overview">
    <div className="overview-heading"><div><span className="section-kicker">OPERATIONS SNAPSHOT</span><h2>商品与交付总览</h2></div><span>{loading ? '正在同步数据' : '当前部署实时汇总'}</span></div>
    <div className="metric-grid">
      <article><PackagePlus size={17} /><span>商品</span><strong>{products.length}</strong><small>{activeProducts} 个已发布</small></article>
      <article><KeyRound size={17} /><span>兑换码</span><strong>{totalCodes}</strong><small>{totalCodes - redeemed} 个未兑换或已停用</small></article>
      <article><Check size={17} /><span>已兑换</span><strong>{redeemed}</strong><small>{totalCodes ? Math.round(redeemed / totalCodes * 100) : 0}% 兑换率</small></article>
      <article><BarChart3 size={17} /><span>文件请求</span><strong>{downloadEvents}</strong><small>累计下载事件</small></article>
    </div>
    <div className="product-performance">
      <div className="product-performance-head"><span>商品</span><span>兑换码分布</span><span>已兑换</span><span>下载</span></div>
      {productRows.map((row) => <article key={row.product.id}><div><strong>{row.product.name}</strong><small>{productStatusLabel(row.product.status)}</small></div><div className="performance-bar"><i style={{ width: `${Math.max(4, row.codes / maxCodes * 100)}%` }} /><span>{row.codes}</span></div><strong>{row.redeemed}</strong><strong>{row.downloads}</strong></article>)}
      {!productRows.length && <div className="empty-state">创建商品后将在这里显示交付图谱。</div>}
    </div>
    <MerchantAnalyticsPanel token={token} />
  </section>
}

// 分析窗口固定 7/30/90 天（后端只接受这三档），默认 30 天。
const ANALYTICS_WINDOWS: AnalyticsWindowDays[] = [7, 30, 90]

// 导出当前窗口的 daily/totals/top_products 为 CSV（带 UTF-8 BOM，Excel 直接可读）。
function downloadAnalyticsCSV(data: MerchantAnalytics) {
  const blob = new Blob([buildAnalyticsCSV(data)], { type: 'text/csv;charset=utf-8' })
  const objectURL = URL.createObjectURL(blob)
  try {
    const anchor = document.createElement('a')
    anchor.href = objectURL
    anchor.download = analyticsCSVFilename(data)
    anchor.rel = 'noopener'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    URL.revokeObjectURL(objectURL)
  }
}

// 运营分析面板：窗口 7/30/90 天切换，切换时用 placeholderData 保留上一份数据，
// 不会闪空重排；数据来自后端 /analytics 口径，首次加载失败或无数据时整块隐藏，
// 不影响「商品与交付总览」的加载与错误处理。
function MerchantAnalyticsPanel({ token }: { token: string }) {
  const [days, setDays] = useState<AnalyticsWindowDays>(30)
  const analytics = useQuery({
    queryKey: ['merchant-analytics', token, days],
    queryFn: () => loadMerchantAnalytics(token, days),
    enabled: token.length > 0,
    retry: false,
    placeholderData: keepPreviousData,
  })
  if (!analytics.data) return null
  const data = analytics.data
  const pendingWindow = analytics.isPlaceholderData || analytics.isFetching || days !== data.window_days
  const exportable = data.daily.length > 0 || data.top_products.length > 0
  const peak = Math.max(1, ...data.daily.map((point) => Math.max(point.redemptions, point.downloads)))
  const topPeak = Math.max(1, ...data.top_products.map((item) => Math.max(item.redemptions, item.downloads)))
  const firstDay = data.daily[0]?.date ?? ''
  const lastDay = data.daily[data.daily.length - 1]?.date ?? ''
  const expiringNote = data.expiring_codes ? `${data.expiring_codes} 个兑换码将在 ${data.expiring_within_days} 天内到期` : `${data.expiring_within_days} 天内没有待兑换码到期`
  // 切窗口期间保留上一份数据，这里只补一句状态说明，避免用户以为数字没变。
  const windowNote = !pendingWindow
    ? `已统计 ${firstDay || '—'} 至 ${lastDay || '—'}`
    : analytics.isError
      ? `载入近 ${days} 天数据失败，当前显示近 ${data.window_days} 天结果`
      : `正在载入近 ${days} 天数据，当前显示近 ${data.window_days} 天结果`
  return <section className="analytics-panel" aria-label={`近 ${data.window_days} 天运营分析`}>
    <div className="overview-heading">
      <div><span className="section-kicker">MERCHANT ANALYTICS</span><h2>近 {days} 天运营分析</h2></div>
      <div className="analytics-controls">
        <div className="analytics-window-group" role="group" aria-label="选择分析窗口">
          {ANALYTICS_WINDOWS.map((option) => <button
            key={option}
            className={days === option ? 'analytics-window-button is-active' : 'analytics-window-button'}
            type="button"
            aria-pressed={days === option}
            title={`查看近 ${option} 天数据`}
            onClick={() => setDays(option)}
          >{option} 天</button>)}
        </div>
        <button
          className="button button-secondary button-small"
          type="button"
          title={exportable ? `导出近 ${data.window_days} 天数据为 CSV` : '当前窗口还没有可导出的数据'}
          disabled={!exportable}
          onClick={() => downloadAnalyticsCSV(data)}
        ><Download size={14} aria-hidden="true" />导出 CSV</button>
      </div>
    </div>
    <p className="analytics-note">{expiringNote} · {windowNote}</p>
    <div className="metric-grid">
      <article><TicketCheck size={17} aria-hidden="true" /><span>兑换数</span><strong>{data.totals.redemptions}</strong><small>窗口内完成兑换的凭证</small></article>
      <article><Download size={17} aria-hidden="true" /><span>下载数</span><strong>{data.totals.downloads}</strong><small>窗口内开始的文件下载</small></article>
      <article><HandCoins size={17} aria-hidden="true" /><span>退款数</span><strong>{data.totals.refunds}</strong><small>窗口内发生的退款</small></article>
      <article><ShieldCheck size={17} aria-hidden="true" /><span>活跃权益</span><strong>{data.totals.active_entitlements}</strong><small>当前仍可交付的权益</small></article>
    </div>
    <div className="analytics-columns">
      <div className="analytics-chart">
        <div className="analytics-chart-head"><span>每日兑换 / 下载</span><span className="analytics-legend"><i className="analytics-legend-dot analytics-legend-dot--redeem" aria-hidden="true" />兑换<i className="analytics-legend-dot analytics-legend-dot--download" aria-hidden="true" />下载</span></div>
        <div className="analytics-bars" role="img" aria-label={`近 ${data.window_days} 天每日兑换与下载`}>
          {data.daily.map((point) => <div className="analytics-day" key={point.date} title={`${point.date} · 兑换 ${point.redemptions} · 下载 ${point.downloads}`}>
            <i className="analytics-bar analytics-bar--redeem" style={{ height: `${Math.max(2, point.redemptions / peak * 100)}%` }} />
            <i className="analytics-bar analytics-bar--download" style={{ height: `${Math.max(2, point.downloads / peak * 100)}%` }} />
          </div>)}
        </div>
        <div className="analytics-chart-foot"><span>{firstDay}</span><span>{lastDay}</span></div>
      </div>
      <div className="analytics-top">
        <div className="analytics-top-head"><span>Top 商品</span><span>兑换 / 下载</span></div>
        {data.top_products.length ? data.top_products.map((item) => <article key={item.product_id}>
          <div><strong>{item.name}</strong><small>兑换 {item.redemptions} · 下载 {item.downloads}</small></div>
          <div className="analytics-top-bar"><i style={{ width: `${Math.max(4, Math.max(item.redemptions, item.downloads) / topPeak * 100)}%` }} /></div>
        </article>) : <div className="empty-state">近 {data.window_days} 天还没有兑换或下载记录。</div>}
      </div>
    </div>
  </section>
}

function ActivityRow({ item, token, canManage, selectable, checked, onToggle, onChanged, onError }: { item: AdminActivity; token: string; canManage: boolean; selectable?: boolean; checked?: boolean; onToggle?: (codeId: string) => void; onChanged: (message: string) => void; onError: (error: Error) => void }) {
  const confirm = useConfirm()
  const mutation = useMutation({
    mutationFn: (input: { action: CodeAction; reason?: string }) => updateCodeAction(token, item.code_id, input.action, input.reason),
    onSuccess: (_result, input) => onChanged(input.action === 'REFUND' ? `凭证尾号 ${item.code_suffix} 已完成退款，交付权益已失效。` : '兑换凭证状态已更新。'),
    onError: (error) => onError(new Error(describeError(error))),
  })
  const suspended = item.code_status === 'SUSPENDED'
  const terminal = ['REVOKED', 'REFUNDED', 'EXPIRED'].includes(item.code_status)
  function revoke() {
    confirmThen(confirm, {
      title: `撤销凭证尾号 ${item.code_suffix}？`,
      description: '已生成的交付权限会立即失效，买家将无法继续下载。',
      confirmLabel: '撤销',
      tone: 'danger',
    }, () => mutation.mutate({ action: 'REVOKE' }))
  }
  function refund() {
    const reason = window.prompt(`为凭证尾号 ${item.code_suffix} 办理退款？可填写退款原因（留空表示不填写）。`)
    if (reason === null) return
    mutation.mutate({ action: 'REFUND', reason: reason.trim() ? reason.trim().slice(0, 300) : undefined })
  }
  return (
    <article className="activity-row">
      <div className="activity-code">
        {selectable ? (
          <label className="activity-select">
            <input type="checkbox" checked={checked ?? false} onChange={() => onToggle?.(item.code_id)} aria-label={`选择尾号 ${item.code_suffix} 的兑换码`} />
            <code>•••• {item.code_suffix}</code>
          </label>
        ) : <code>•••• {item.code_suffix}</code>}
        <span className={`status-pill status-pill--${item.code_status.toLowerCase()}`}>{statusLabel(item.code_status)}</span>
      </div>
      <div className="activity-product"><strong>{item.product_name}</strong><span>{item.external_order_ref ? `订单 ${item.external_order_ref}` : '未关联外部订单'}</span></div>
      <div className="activity-dates"><span>{item.redeemed_at ? `已兑换 ${new Date(item.redeemed_at).toLocaleDateString('zh-CN')}` : `兑换截止 ${new Date(item.code_expires_at).toLocaleDateString('zh-CN')}`}</span><span>{item.entitlement_until ? `权益至 ${new Date(item.entitlement_until).toLocaleDateString('zh-CN')}` : '尚未建立权益'}</span></div>
      <div className="activity-downloads"><strong>{item.downloads_issued}</strong><span>已签发下载票据</span><small>{item.download_events} 次文件请求</small></div>
      <div className="activity-refund">
        <span>退款来源</span>
        {item.refund_source ? <strong>{item.refund_source === 'WEBHOOK' ? '外部同步' : '手工退款'}</strong> : <strong>未退款</strong>}
        {item.refunded_at && <small>{new Date(item.refunded_at).toLocaleDateString('zh-CN')}</small>}
        {item.refund_reason && <small title={item.refund_reason}>{item.refund_reason}</small>}
      </div>
      <div className="activity-actions">
        {canManage && !terminal && <button className="icon-button icon-button--small activity-refund-button" title="退款并失效交付权益" aria-label="退款" disabled={mutation.isPending} onClick={refund}><HandCoins size={15} aria-hidden="true" /></button>}
        {!terminal && <button className="icon-button icon-button--small" title={suspended ? '恢复兑换/交付' : '暂停兑换/交付'} aria-label={suspended ? '恢复兑换/交付' : '暂停兑换/交付'} disabled={mutation.isPending} onClick={() => mutation.mutate({ action: suspended ? 'RESUME' : 'SUSPEND' })}>{suspended ? <RotateCcw size={15} aria-hidden="true" /> : <Pause size={15} aria-hidden="true" />}</button>}
        {!terminal && <button className="icon-button icon-button--small icon-button--danger" title="撤销兑换凭证" aria-label="撤销兑换凭证" disabled={mutation.isPending} onClick={revoke}><Ban size={15} aria-hidden="true" /></button>}
      </div>
    </article>
  )
}

function statusLabel(status: string) {
  const labels: Record<string, string> = { ASSIGNED: '待兑换', REDEEMED: '已兑换', SUSPENDED: '已暂停', REVOKED: '已撤销', REFUNDED: '已退款', EXPIRED: '已过期' }
  return labels[status] ?? status
}

// 批量动作在 toast 与结果标题里用同一个动词，避免“已暂停”和“暂停成功”两种说法。
function bulkActionLabel(action: CodeAction) {
  const labels: Record<CodeAction, string> = { SUSPEND: '暂停', RESUME: '恢复', REVOKE: '撤销', REFUND: '退款' }
  return labels[action] ?? action
}

// 后端按单条动作的合法性与状态机给出英文原因；这里只翻译已知语义，
// 未知原因原样展示，避免把有效信息吞掉。
function bulkSkipReason(action: CodeAction, skip: BulkCodeSkip) {
  const known: Record<string, string> = {
    'This code already has that status.': `该兑换码已经是${bulkActionLabel(action)}状态。`,
    'This delivery period has ended or the entitlement is not suspended.': '交付期已结束，或权益不处于暂停状态，无法恢复。',
    'Only an assigned code can be suspended.': '只有待兑换的兑换码可以暂停。',
    'Only a redeemed code can be refunded.': '只有已兑换的兑换码可以退款。',
    'This code is expired.': '兑换码已过期。',
  }
  return known[skip.reason] ?? skip.reason ?? '未满足状态条件，已跳过。'
}

type ProductProfileForm = {
  name: string
  description: string
  detail: string
  highlights: string
  licenseTerms: string
  requirements: string
  supportPeriod: string
  updatePolicy: ProductUpdatePolicy
  updateUntil: string
}

const UPDATE_POLICY_LABELS: Record<ProductUpdatePolicy, string> = {
  LIFETIME: '有效期内免费更新',
  TILL_DATE: '更新至指定日期',
  CURRENT_ONLY: '仅当前版本',
}

const UPDATE_POLICY_HINTS: Record<ProductUpdatePolicy, string> = {
  LIFETIME: '买家在权益有效期内可持续获得该商品后续发布的新版本。',
  TILL_DATE: '买家可更新至截止时间之前发布的版本；截止后仅保留已获得的版本。',
  CURRENT_ONLY: '买家仅访问兑换时绑定的版本，不会自动获得后续更新。',
}

function padTwo(value: number) {
  return String(value).padStart(2, '0')
}

function toLocalDateTimeInput(value?: string | null) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return `${date.getFullYear()}-${padTwo(date.getMonth() + 1)}-${padTwo(date.getDate())}T${padTwo(date.getHours())}:${padTwo(date.getMinutes())}`
}

function toRFC3339(value: string) {
  if (!value) return null
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? null : date.toISOString()
}

function splitHighlights(value: string) {
  return value.split('\n').map((line) => line.trim()).filter(Boolean)
}

function productProfileForm(product?: Product): ProductProfileForm {
  return {
    name: product?.name ?? '',
    description: product?.description ?? '',
    detail: product?.detail ?? '',
    highlights: (product?.highlights ?? []).join('\n'),
    licenseTerms: product?.license_terms ?? '',
    requirements: product?.requirements ?? '',
    supportPeriod: product?.support_period ?? '',
    updatePolicy: product?.update_policy ?? 'LIFETIME',
    updateUntil: toLocalDateTimeInput(product?.update_until),
  }
}

function ProductEditor({ token, product, isCreating, onSaved, onNotice, onError }: { token: string; product?: Product; isCreating: boolean; onSaved: (product: Product) => Promise<void>; onNotice: (message: string) => void; onError: (error: Error) => void }) {
  const confirm = useConfirm()
  const queryClient = useQueryClient()
  const [name, setName] = useState(product?.name ?? '')
  const [description, setDescription] = useState(product?.description ?? '')
  const [detail, setDetail] = useState(product?.detail ?? '')
  const [highlights, setHighlights] = useState(() => (product?.highlights ?? []).join('\n'))
  const [licenseTerms, setLicenseTerms] = useState(product?.license_terms ?? '')
  const [requirements, setRequirements] = useState(product?.requirements ?? '')
  const [supportPeriod, setSupportPeriod] = useState(product?.support_period ?? '')
  const [updatePolicy, setUpdatePolicy] = useState<ProductUpdatePolicy>(product?.update_policy ?? 'LIFETIME')
  const [updateUntil, setUpdateUntil] = useState(() => toLocalDateTimeInput(product?.update_until))
  const [profileError, setProfileError] = useState('')
  const [sessionImages, setSessionImages] = useState(product?.images ?? [])
  const savedProfile = useMemo(() => productProfileForm(product), [product])
  const currentProfile = useMemo<ProductProfileForm>(() => ({ name, description, detail, highlights, licenseTerms, requirements, supportPeriod, updatePolicy, updateUntil }), [name, description, detail, highlights, licenseTerms, requirements, supportPeriod, updatePolicy, updateUntil])
  const dirty = (Object.keys(savedProfile) as Array<keyof ProductProfileForm>).some((key) => savedProfile[key] !== currentProfile[key])
  const parsedHighlights = useMemo(() => splitHighlights(highlights), [highlights])
  const imageURLs = usePrivateProductImageURLs(token, product?.id ?? '', sessionImages)
  const pasteImageMutation = useMutation({
    mutationFn: (file: File) => uploadProductImage(token, product!.id, file, file.name.replace(/\.[^.]+$/, '') || '粘贴图片'),
    onSuccess: (image) => {
      setSessionImages((current) => [...current, image])
      setDetail((current) => `${current.trimEnd()}\n\n![${image.alt_text || '商品效果图'}](${image.url})\n`)
      void queryClient.invalidateQueries({ queryKey: ['product-images', token, product?.id] })
      onNotice('剪贴板图片已上传，并以 Markdown 图片语法插入详细介绍。')
    },
    onError,
  })
  const productImageKey = product?.images?.map((image) => image.id).join(',') ?? ''
  useEffect(() => { setSessionImages(product?.images ?? []) }, [product?.id, productImageKey])

  function buildDraft(): ProductDraftInput {
    return {
      name,
      description,
      detail,
      highlights: splitHighlights(highlights),
      license_terms: licenseTerms,
      requirements,
      support_period: supportPeriod,
      update_policy: updatePolicy,
      update_until: updatePolicy === 'TILL_DATE' ? toRFC3339(updateUntil) : null,
    }
  }

  function validateProfile() {
    const items = splitHighlights(highlights)
    if (items.length > 8) return '商品亮点最多 8 条，请合并或删除多余条目。'
    const longIndex = items.findIndex((item) => item.length > 120)
    if (longIndex >= 0) return `第 ${longIndex + 1} 条亮点超过 120 字，请精简后保存。`
    if (licenseTerms.trim().length > 2000) return '授权说明不能超过 2000 字。'
    if (requirements.trim().length > 2000) return '技术要求不能超过 2000 字。'
    if (supportPeriod.trim().length > 120) return '支持期不能超过 120 字。'
    if (updatePolicy === 'TILL_DATE' && !updateUntil) return '更新策略为“更新至指定日期”时，必须选择截止日期与时间。'
    return ''
  }

  const mutation = useMutation({
    mutationFn: async (targetStatus?: Product['status']) => {
      const draft = buildDraft()
      let item = product
        ? await updateProduct(token, product.id, draft)
        : await createProduct(token, draft, targetStatus === 'ACTIVE' ? 'ACTIVE' : 'DRAFT')
      if (product && targetStatus && item.status !== targetStatus) item = await updateProductStatus(token, item.id, targetStatus)
      return item
    },
    onSuccess: async (item, targetStatus) => {
      setProfileError('')
      await onSaved(item)
      if (targetStatus === 'ACTIVE') onNotice(`「${item.name}」已发布，公开目录现在可以看到。`)
      else if (targetStatus === 'DRAFT') onNotice(`「${item.name}」已转为草稿，公开目录已隐藏。`)
      else if (targetStatus === 'ARCHIVED') onNotice(`「${item.name}」已归档。`)
      else onNotice(isCreating ? `「${item.name}」已保存为草稿。` : '商品内容已保存。')
    },
    onError: (error) => onError(new Error(describeError(error))),
  })

  const previewProduct: Product = {
    id: product?.id ?? 'draft',
    name,
    description,
    detail,
    status: product?.status ?? 'DRAFT',
    asset_count: product?.asset_count ?? 0,
    images: sessionImages,
    highlights: parsedHighlights,
    license_terms: licenseTerms,
    requirements,
    support_period: supportPeriod,
    update_policy: updatePolicy,
    update_until: updatePolicy === 'TILL_DATE' ? toRFC3339(updateUntil) : null,
  }
  const canSave = name.trim().length > 0 && (isCreating || dirty)
  const busy = mutation.isPending

  function submitProfile(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!canSave) return
    const message = validateProfile()
    if (message) {
      setProfileError(message)
      return
    }
    setProfileError('')
    mutation.mutate(undefined)
  }

  function archiveProduct() {
    if (!product) return
    confirmThen(confirm, {
      title: `归档商品「${product.name}」？`,
      description: '归档后停止公开展示，并暂停新增素材与兑换码。',
      details: ['已售出的权益不受影响，买家仍可下载', '可随时在商品状态里恢复'],
      confirmLabel: '归档',
      tone: 'danger',
    }, () => mutation.mutate('ARCHIVED'))
  }

  function pasteDetailImage(event: ClipboardEvent<HTMLTextAreaElement>) {
    const item = Array.from(event.clipboardData.items).find((entry) => entry.kind === 'file' && entry.type.startsWith('image/'))
    const file = item?.getAsFile()
    if (!file) return
    event.preventDefault()
    if (!product) {
      onNotice('先保存商品草稿，再把剪贴板图片粘贴到详细介绍中。')
      return
    }
    pasteImageMutation.mutate(new File([file], `clipboard-${Date.now()}.${file.type.split('/')[1] || 'png'}`, { type: file.type }))
  }

  if (!product && !isCreating) {
    return <div className="product-studio-empty"><Eye size={22} /><strong>选择一个商品开始编辑</strong><span>也可以新建草稿，并在发布前检查最终详情页。</span></div>
  }

  return (
    <div className="product-editor-layout">
      <form className="product-editor-form stack-form" onSubmit={submitProfile}>
        <div className="editor-state-row">
          <span className={`status-pill status-pill--${previewProduct.status.toLowerCase()}`}>{productStatusLabel(previewProduct.status)}</span>
          <span className={dirty || isCreating ? 'editor-save-state is-dirty' : 'editor-save-state'}>{dirty || isCreating ? '有未保存内容' : '内容已保存'}</span>
        </div>
        {product && <div className="product-ownership"><span>商品归属</span><strong>{product.tenant_name || '当前空间'}</strong><small>{product.owner_name ? `负责人：${product.owner_name}` : '负责人信息待补充'}</small></div>}
        <label htmlFor="editor-product-name">商品名称</label>
        <input id="editor-product-name" value={name} onChange={(event) => setName(event.target.value)} maxLength={120} required placeholder="例如：NOVER Starter Kit" />
        <div className="editor-field-meta"><label htmlFor="editor-product-description">商品简介</label><span>{description.length} / 2000</span></div>
        <textarea id="editor-product-description" value={description} onChange={(event) => setDescription(event.target.value)} maxLength={2000} rows={4} placeholder="用一到两句话说明内容与适用对象" />
        <div className="editor-field-meta"><label htmlFor="editor-product-detail">详细介绍 · Markdown</label><span>{detail.length} / 6000</span></div>
        <textarea id="editor-product-detail" value={detail} onChange={(event) => setDetail(event.target.value)} onPaste={pasteDetailImage} maxLength={6000} rows={10} placeholder={'支持 Markdown：标题、列表、链接、代码块。\n\n保存草稿后，可直接把剪贴板图片粘贴到这里。'} />
        <p className="field-note">右侧实时渲染 Markdown。粘贴的图片会上传为当前商品效果图，并自动插入图片语法。</p>

        <div className="editor-profile-block">
          <div className="editor-profile-heading"><span className="section-kicker">STEP 01 · PROFILE</span><h3>资料与更新策略</h3><span>这些结构化资料用于公开详情页与售后说明；保存后立即生效。</span></div>
          <div className="editor-field-meta"><label htmlFor="editor-product-highlights">商品亮点</label><span>{parsedHighlights.length} / 8 条 · 每行一条，单条 ≤ 120 字</span></div>
          <textarea id="editor-product-highlights" value={highlights} onChange={(event) => setHighlights(event.target.value)} rows={4} placeholder={'每行一条，例如：\n包含完整源码与部署文档\n一年内免费更新'} />
          {parsedHighlights.some((item) => item.length > 120) && <p className="field-note field-note--warn">有单条亮点超过 120 字，请精简后保存。</p>}
          <div className="editor-field-meta"><label htmlFor="editor-product-license">授权说明</label><span>{licenseTerms.length} / 2000</span></div>
          <textarea id="editor-product-license" value={licenseTerms} onChange={(event) => setLicenseTerms(event.target.value)} maxLength={2000} rows={3} placeholder="例如：允许个人与商业项目使用，不得转售原始文件。" />
          <div className="editor-field-meta"><label htmlFor="editor-product-requirements">技术要求</label><span>{requirements.length} / 2000</span></div>
          <textarea id="editor-product-requirements" value={requirements} onChange={(event) => setRequirements(event.target.value)} maxLength={2000} rows={3} placeholder="例如：Node.js 20+；支持现代浏览器。" />
          <div className="editor-profile-grid">
            <label htmlFor="editor-product-support">支持期<input id="editor-product-support" value={supportPeriod} onChange={(event) => setSupportPeriod(event.target.value)} maxLength={120} placeholder="例如：购买后 12 个月内" /></label>
            <label htmlFor="editor-product-policy">更新策略<select id="editor-product-policy" value={updatePolicy} onChange={(event) => setUpdatePolicy(event.target.value as ProductUpdatePolicy)}>{(Object.keys(UPDATE_POLICY_LABELS) as ProductUpdatePolicy[]).map((policy) => <option value={policy} key={policy}>{UPDATE_POLICY_LABELS[policy]}</option>)}</select></label>
          </div>
          <p className="field-note">{UPDATE_POLICY_HINTS[updatePolicy]}</p>
          {updatePolicy === 'TILL_DATE' && <label htmlFor="editor-product-update-until">更新截至日期与时间<input id="editor-product-update-until" type="datetime-local" value={updateUntil} onChange={(event) => setUpdateUntil(event.target.value)} required /></label>}
        </div>
        {profileError && <StatusMessage>{profileError}</StatusMessage>}
        <div className="editor-actions">
          <button className="button button-secondary" type="submit" disabled={!canSave || busy}><Save size={15} />{isCreating ? '保存草稿' : '保存修改'}</button>
          {!isCreating && product?.status === 'ACTIVE' && <button className="button button-secondary" type="button" disabled={busy} onClick={() => mutation.mutate('DRAFT')}><RotateCcw size={15} />下架为草稿</button>}
          {product && product.status !== 'ARCHIVED' && <button className="text-icon-button editor-archive" type="button" disabled={busy} onClick={archiveProduct}><Archive size={14} />归档</button>}
        </div>
      </form>
      <div className="product-editor-preview">
        <div className="preview-toolbar"><div><Eye size={14} /><strong>买家页面预览</strong></div><span>实时同步 · 响应式</span></div>
        <div className="preview-viewport"><ProductDetailView product={previewProduct} preview imageURLs={imageURLs} /></div>
      </div>
    </div>
  )
}

function usePrivateProductImageURLs(token: string, productId: string, images: ProductImage[]) {
  const [urls, setURLs] = useState<Record<string, string>>({})
  const imageKey = images.map((image) => image.id).join(',')
  useEffect(() => {
    let active = true
    const createdURLs: string[] = []
    setURLs({})
    if (!productId || !imageKey) return () => undefined
    void Promise.all(images.map(async (image) => {
      const blob = await loadProductImageBlob(token, productId, image.id)
      const url = URL.createObjectURL(blob)
      createdURLs.push(url)
      return [image.id, url] as const
    })).then((entries) => { if (active) setURLs(Object.fromEntries(entries)) }).catch(() => { if (active) setURLs({}) })
    return () => {
      active = false
      createdURLs.forEach((url) => URL.revokeObjectURL(url))
    }
  }, [token, productId, imageKey]) // Image IDs are the stable cache identity for the saved gallery.
  return urls
}

function AssetUpload({ token, productId, enabled, onUploaded, onError }: { token: string; productId: string; enabled: boolean; onUploaded: () => Promise<void> | void; onError: (error: Error) => void }) {
  const confirm = useConfirm()
  const [file, setFile] = useState<File | null>(null)
  const [releaseId, setReleaseId] = useState('')
  const queryClient = useQueryClient()
  const releases = useQuery({ queryKey: ['product-releases', token, productId], queryFn: () => loadProductReleases(token, productId), enabled: Boolean(productId), retry: false })
  const assets = useQuery({ queryKey: ['product-assets', token, productId], queryFn: () => loadProductAssets(token, productId), enabled: Boolean(productId), retry: false })
  const draftReleases = useMemo(() => (releases.data?.items ?? []).filter((item) => item.status === 'DRAFT'), [releases.data?.items])
  useEffect(() => { setReleaseId(''); setFile(null) }, [productId])
  useEffect(() => {
    const nextReleaseId = draftReleases.some((item) => item.id === releaseId) ? releaseId : (draftReleases[0]?.id ?? '')
    if (nextReleaseId !== releaseId) setReleaseId(nextReleaseId)
  }, [draftReleases, releaseId])
  const refreshAssets = async () => { await Promise.all([queryClient.invalidateQueries({ queryKey: ['product-releases', token, productId] }), queryClient.invalidateQueries({ queryKey: ['product-assets', token, productId] })]); await onUploaded() }
  const mutation = useMutation({ mutationFn: () => uploadAsset(token, productId, releaseId, file!), onSuccess: async () => { setFile(null); await refreshAssets() }, onError })
  const deleteMutation = useMutation({ mutationFn: (assetId: string) => deleteDraftAsset(token, productId, assetId), onSuccess: refreshAssets, onError })
  return (
    <div className="asset-management"><form className="stack-form compact-form" onSubmit={(event) => { event.preventDefault(); if (file) mutation.mutate() }}>
      <label htmlFor="asset-release">绑定版本</label>
      <select id="asset-release" value={releaseId} onChange={(event) => setReleaseId(event.target.value)} disabled={!draftReleases.length || !enabled}><option value="">选择版本草稿</option>{draftReleases.map((release) => <option value={release.id} key={release.id}>{release.version} · {release.asset_count} 个文件</option>)}</select>
      <label htmlFor="asset-file">选择交付文件</label>
      <input id="asset-file" className="file-input" type="file" onChange={(event) => setFile(event.target.files?.[0] ?? null)} disabled={!productId || !releaseId || !enabled} />
      <p className="field-note">文件必须绑定版本草稿；发布版本后，该版本及后续更新将按买家权益范围展示。</p>
      {productId && !draftReleases.length && <StatusMessage kind="info">先在版本管理中创建版本草稿，再上传交付文件。</StatusMessage>}
      <button className="button button-secondary" type="submit" disabled={!file || !productId || !releaseId || !enabled || mutation.isPending}><FileUp size={16} />{mutation.isPending ? '上传中…' : '上传到所选版本'}</button>
    </form><div className="asset-list-header"><strong>已上传文件</strong><span>{assets.data?.items.length ?? 0} 个</span></div>
    {assets.isLoading ? <p className="field-note">正在读取文件…</p> : assets.isError ? <StatusMessage>{assets.error.message}</StatusMessage> : assets.data?.items.length ? <div className="asset-list">{assets.data.items.map((item) => {
      const status = releases.data?.items.find((release) => release.id === item.release_id)?.status
      return <div className="asset-list-row" key={item.id}><div><strong title={item.file_name}>{item.file_name}</strong><span>{item.release_version || '历史交付'} · {(item.size_bytes / 1024 / 1024).toFixed(2)} MB · SHA-256 {item.sha256.slice(0, 12)}…</span></div>{status === 'DRAFT' ? <button className="icon-button icon-button--small icon-button--danger" type="button" title="删除草稿文件" aria-label={`删除草稿文件 ${item.file_name}`} disabled={deleteMutation.isPending} onClick={() => confirmThen(confirm, { title: `删除草稿文件「${item.file_name}」？`, description: '草稿文件删除后需要重新上传；已发布版本的文件不受影响。', confirmLabel: '删除', tone: 'danger' }, () => deleteMutation.mutate(item.id))}><Trash2 size={15} aria-hidden="true" /></button> : <span className="asset-locked-label"><LockKeyhole size={13} />{status === 'PUBLISHED' ? '已发布' : '只读'}</span>}</div>
    })}</div> : <p className="field-note">当前商品尚未上传交付文件。</p>}</div>
  )
}

type ProductWizardStep = {
  targetId: string
  label: string
  hint: string
  done: boolean
}

// 发布向导的跳转：区块用稳定 id 定位，prefers-reduced-motion 下改用即时滚动。
function scrollToProductSection(targetId: string) {
  const target = document.getElementById(targetId)
  if (!target) return
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  target.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'start' })
}

function ProductPublishWizard({ token, product, isCreating }: { token: string; product?: Product; isCreating: boolean }) {
  // 与版本管理、交付文件区共用同一 query key，命中缓存时不额外请求。
  const releases = useQuery({ queryKey: ['product-releases', token, product?.id], queryFn: () => loadProductReleases(token, product!.id), enabled: Boolean(product?.id), retry: false })
  const releaseItems = releases.data?.items ?? []
  const publishedVersion = product?.current_release_version ?? ''
  const hasContent = Boolean(product?.name.trim() && product.description.trim())
  const imageCount = product?.images?.length ?? 0
  const assetCount = product?.asset_count ?? 0
  const published = product?.status === 'ACTIVE'
  const steps: ProductWizardStep[] = [
    {
      targetId: 'product-content',
      label: '商品资料',
      done: hasContent,
      hint: !product ? (isCreating ? '填写名称与简介后保存草稿。' : '先新建或选择商品草稿。') : hasContent ? '名称与简介已保存。' : '还缺商品名称或简介。',
    },
    {
      targetId: 'product-images',
      label: '效果图',
      done: imageCount > 0,
      hint: imageCount > 0 ? `已上传 ${imageCount} 张效果图。` : '建议至少 1 张，非发布必需。',
    },
    {
      targetId: 'product-versions',
      label: '版本',
      done: releaseItems.length > 0,
      hint: !product ? '保存商品后创建版本草稿。' : releases.isLoading ? '正在读取版本…' : releases.isError ? '版本状态读取失败，可到版本区块重试。' : publishedVersion ? `最新已发布版本 ${publishedVersion}。` : releaseItems.length ? `${releaseItems.length} 个版本草稿，尚未发布。` : '还没有版本，先创建版本草稿。',
    },
    {
      targetId: 'product-assets',
      label: '交付文件',
      done: assetCount > 0,
      hint: assetCount > 0 ? `已绑定 ${assetCount} 个交付文件。` : '发布前至少需要 1 个交付文件。',
    },
    {
      targetId: 'product-publish',
      label: '发布',
      done: published,
      hint: published ? '商品已在公开目录展示。' : !product ? '完成前四步后发布。' : product.status === 'ARCHIVED' ? '商品已归档，可在发布区恢复并发布。' : assetCount > 0 ? '资料与文件就绪，可执行发布。' : '上传交付文件后即可发布。',
    },
  ]
  const readyCount = steps.filter((step) => step.done).length
  return (
    <section className="admin-section product-publish-wizard" aria-labelledby="product-publish-wizard-heading">
      <div className="product-wizard-head">
        <div className="admin-section-heading"><div className="tool-icon tool-icon--green"><Check size={18} /></div><div><span className="section-kicker">PUBLISH GUIDE</span><h2 id="product-publish-wizard-heading">商品发布向导</h2></div></div>
        <span className="product-wizard-count" role="status" aria-live="polite">{readyCount}/5 步就绪</span>
      </div>
      <p className="product-wizard-lead">按顺序补齐资料、效果图、版本与交付文件后再发布；点任意一步可直接跳到对应区块。</p>
      <div className="product-wizard-meter" aria-hidden="true"><i style={{ width: `${readyCount * 20}%` }} /></div>
      <ol className="product-wizard-steps">
        {steps.map((step, index) => (
          <li key={step.targetId} className={`product-wizard-step ${step.done ? 'is-ready' : ''}`}>
            <button type="button" className="product-wizard-step-button" title={`跳到「${step.label}」区块`} aria-label={`第 ${index + 1} 步：${step.label}，${step.done ? '已完成' : '待完成'}；跳到对应区块`} onClick={() => scrollToProductSection(step.targetId)}>
              <span className="product-wizard-step-top"><span className="product-wizard-step-index">{index + 1}</span><span className="product-wizard-step-state">{step.done ? '已完成' : '待完成'}</span></span>
              <strong className="product-wizard-step-label">{step.label}</strong>
              <small className="product-wizard-step-hint">{step.hint}</small>
            </button>
          </li>
        ))}
      </ol>
    </section>
  )
}

function ProductPublishControl({ token, product, onPublished, onError }: { token: string; product?: Product; onPublished: () => Promise<void> | void; onError: (error: Error) => void }) {
  const mutation = useMutation({ mutationFn: () => updateProductStatus(token, product!.id, 'ACTIVE'), onSuccess: onPublished, onError })
  const hasContent = Boolean(product?.name.trim() && product.description.trim())
  const hasDelivery = (product?.asset_count ?? 0) > 0
  const published = product?.status === 'ACTIVE'
  return (
    <div className="publish-product-control">
      <div className="publish-checklist" aria-label="发布检查">
        <span className={hasContent ? 'is-ready' : ''}><Check size={15} />商品内容已保存</span>
        <span className={(product?.images?.length ?? 0) > 0 ? 'is-ready' : ''}><Check size={15} />效果图片 <small>建议</small></span>
        <span className={hasDelivery ? 'is-ready' : ''}><Check size={15} />交付文件 <small>必需</small></span>
      </div>
      <div className="publish-product-action">
        <div><strong>{published ? '商品已在公开目录展示' : '完成前三步后发布商品'}</strong><span>{!product ? '先创建并保存商品草稿。' : published && !hasDelivery ? '该商品为历史公开示例；请创建版本草稿并上传交付文件。' : published ? '商品已展示；发布版本后即可签发与版本绑定的兑换码。' : !hasDelivery ? '上传至少一个交付文件后才可发布。' : '发布后即可为该商品签发兑换码。'}</span></div>
        <button className="button button-primary" type="button" disabled={!product || !hasContent || !hasDelivery || published || mutation.isPending} onClick={() => mutation.mutate()}><Send size={16} />{mutation.isPending ? '发布中…' : published ? '已发布' : product?.status === 'ARCHIVED' ? '恢复并发布' : '完成并发布'}</button>
      </div>
    </div>
  )
}

function ReleaseManager({ product, token, onNotice, onError }: { product?: Product; token: string; onNotice: (message: string) => void; onError: (error: Error) => void }) {
  const queryClient = useQueryClient()
  const [version, setVersion] = useState('1.0.0')
  const [changelog, setChangelog] = useState('')
  const releases = useQuery({ queryKey: ['product-releases', token, product?.id], queryFn: () => loadProductReleases(token, product!.id), enabled: Boolean(product?.id), retry: false })
  const createMutation = useMutation({
    mutationFn: () => createProductRelease(token, product!.id, version, changelog),
    onSuccess: async () => { setVersion(''); setChangelog(''); await queryClient.invalidateQueries({ queryKey: ['product-releases', token, product?.id] }); onNotice('商品版本草稿已创建。') },
    onError,
  })
  const statusMutation = useMutation({
    mutationFn: ({ releaseId, status }: { releaseId: string; status: ProductRelease['status'] }) => updateProductReleaseStatus(token, product!.id, releaseId, status),
    onSuccess: async (item) => { await queryClient.invalidateQueries({ queryKey: ['product-releases', token, product?.id] }); onNotice(item.status === 'PUBLISHED' ? `版本 ${item.version} 已发布。` : `版本 ${item.version} 已更新为${releaseStatusLabel(item.status)}。`) },
    onError,
  })

  if (!product) return <div className="empty-state">先选择或保存商品，再管理版本。</div>
  const items = releases.data?.items ?? []
  return <div className="release-manager">
    <p className="field-note">版本采用 SemVer 格式。每个版本需要先绑定交付文件，再发布；买家可访问购买起始版本及有效期内的后续更新。</p>
    <form className="release-create-form" onSubmit={(event) => { event.preventDefault(); if (version.trim()) createMutation.mutate() }}>
      <label>版本号<input value={version} onChange={(event) => setVersion(event.target.value)} placeholder="1.0.0" maxLength={64} required /></label>
      <label>更新说明<textarea value={changelog} onChange={(event) => setChangelog(event.target.value)} rows={3} maxLength={6000} placeholder="本版本新增、修复和兼容性说明" /></label>
      <button className="button button-secondary" type="submit" disabled={createMutation.isPending}><Plus size={15} />创建版本草稿</button>
    </form>
    {releases.isError && <StatusMessage>{releases.error.message}</StatusMessage>}
    {releases.isLoading ? <div className="empty-state">正在读取版本…</div> : items.length ? <div className="release-list">{items.map((item) => {
      const canPublish = product.status === 'ACTIVE' && item.asset_count > 0
      const publishTitle = product.status !== 'ACTIVE' ? '先发布商品' : item.asset_count === 0 ? '先为此版本上传交付文件' : '发布版本'
      return <article className="release-row" key={item.id}><div><div className="release-heading"><strong>{item.version}</strong><span className="release-file-count">{item.asset_count} 个文件</span></div><span>{item.changelog || '暂无更新说明'}</span></div><div className="release-row-actions"><span className={`status-pill release-status--${item.status.toLowerCase()}`}>{releaseStatusLabel(item.status)}</span>{item.status === 'DRAFT' && <button className="text-icon-button" type="button" disabled={statusMutation.isPending || !canPublish} title={publishTitle} onClick={() => statusMutation.mutate({ releaseId: item.id, status: 'PUBLISHED' })}><Send size={14} />发布</button>}{item.status === 'PUBLISHED' && <button className="text-icon-button" type="button" disabled={statusMutation.isPending} onClick={() => statusMutation.mutate({ releaseId: item.id, status: 'DRAFT' })}><RotateCcw size={14} />撤回</button>}</div></article>
    })}</div> : <div className="empty-state">还没有版本，先创建一个版本草稿。</div>}
  </div>
}

function releaseStatusLabel(status: ProductRelease['status']) {
  return { DRAFT: '草稿', PUBLISHED: '已发布', ARCHIVED: '已归档' }[status]
}

function CodeIssuer({ token, productId, productName, productStatus, codes, onIssued, onError }: { token: string; productId: string; productName: string; productStatus?: Product['status']; codes: string[]; onIssued: (codes: string[]) => void; onError: (error: Error) => void }) {
  const [count, setCount] = useState(1)
  const [orderRef, setOrderRef] = useState('')
  const [copied, setCopied] = useState(false)
  const [releaseId, setReleaseId] = useState('')
  const releases = useQuery({ queryKey: ['product-releases', token, productId], queryFn: () => loadProductReleases(token, productId), enabled: Boolean(productId), retry: false })
  const publishedReleases = useMemo(() => (releases.data?.items ?? []).filter((item) => item.status === 'PUBLISHED'), [releases.data?.items])
  useEffect(() => { setReleaseId('') }, [productId])
  useEffect(() => {
    const nextReleaseId = publishedReleases.some((item) => item.id === releaseId) ? releaseId : (publishedReleases[0]?.id ?? '')
    if (nextReleaseId !== releaseId) setReleaseId(nextReleaseId)
  }, [publishedReleases, releaseId])
  const mutation = useMutation({
    mutationFn: () => issueCodes(token, productId, { count, code_ttl_days: 90, access_days: 365, max_downloads: 25, external_order_ref: orderRef, release_id: releaseId }),
    onSuccess: ({ codes: nextCodes }) => onIssued(nextCodes),
    onError,
  })
  const active = productStatus === 'ACTIVE'
  async function copyAll() {
    await navigator.clipboard.writeText(codes.join('\n'))
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1600)
  }
  return (
    <div className="stack-form compact-form">
      <div className="code-product-binding"><span className="section-kicker">本批兑换码绑定商品</span><strong>{productName || '请先选择商品'}</strong><span>每个兑换码只创建该商品的领取权益</span></div>
      {productId && !active && <StatusMessage kind="info">先发布当前商品，再签发可交付的兑换码。</StatusMessage>}
      <label htmlFor="code-release">起始版本</label>
      <select id="code-release" value={releaseId} onChange={(event) => setReleaseId(event.target.value)} disabled={!active || !publishedReleases.length}><option value="">选择已发布版本</option>{publishedReleases.map((release) => <option value={release.id} key={release.id}>{release.version} · {release.asset_count} 个文件</option>)}</select>
      <p className="field-note">买家兑换后可访问该版本，以及有效期内后续发布的更新版本。</p>
      {active && !publishedReleases.length && <StatusMessage kind="info">当前商品还没有已发布版本，暂不能签发兑换码。</StatusMessage>}
      <label htmlFor="order-ref">外部订单编号 <span className="optional-label">可选</span></label>
      <input id="order-ref" value={orderRef} onChange={(event) => setOrderRef(event.target.value)} maxLength={200} placeholder="用于售后对账" />
      <label htmlFor="code-count">生成数量</label>
      <div className="number-field"><button type="button" aria-label="减少数量" onClick={() => setCount((value) => Math.max(1, value - 1))}>−</button><input id="code-count" type="number" min={1} max={100} value={count} onChange={(event) => setCount(Number(event.target.value))} /><button type="button" aria-label="增加数量" onClick={() => setCount((value) => Math.min(100, value + 1))}>+</button></div>
      <div className="policy-summary"><span>兑换有效期 <strong>90 天</strong></span><span>领取后可访问 <strong>365 天</strong></span><span>下载额度 <strong>25 次</strong></span></div>
      <button className="button button-primary" type="button" disabled={!productId || !active || !releaseId || mutation.isPending} onClick={() => mutation.mutate()}><KeyRound size={16} />{mutation.isPending ? '签发中…' : '签发兑换码'}</button>
      {codes.length > 0 && <div className="issued-codes"><div className="issued-codes-heading"><span>新签发凭证</span><button className="text-icon-button" onClick={() => void copyAll()}><Copy size={14} />{copied ? '已复制' : '复制全部'}</button></div><pre>{codes.join('\n')}</pre><div className="code-warning"><Check size={14} />兑换码仅在当前后台会话显示，请及时保存。</div></div>}
    </div>
  )
}

function ProductImageManager({ productId, productName, productStatus, token, onUpdated, onError }: { productId: string; productName: string; productStatus?: Product['status']; token: string; onUpdated: () => void; onError: (error: Error) => void }) {
  const confirm = useConfirm()
  const [file, setFile] = useState<File | null>(null)
  const [altText, setAltText] = useState('')
  const [editingImageId, setEditingImageId] = useState<string | null>(null)
  const [editingAlt, setEditingAlt] = useState('')
  const queryClient = useQueryClient()
  const queryKey = ['product-images', token, productId]
  const images = useQuery({ queryKey, queryFn: () => loadProductImages(token, productId), enabled: Boolean(productId), retry: false })
  const uploadMutation = useMutation({
    mutationFn: () => uploadProductImage(token, productId, file!, altText),
    onSuccess: async () => { setFile(null); setAltText(''); await queryClient.invalidateQueries({ queryKey }); onUpdated() },
    onError,
  })
  const deleteMutation = useMutation({
    mutationFn: (imageId: string) => deleteProductImage(token, productId, imageId),
    onSuccess: async () => { await queryClient.invalidateQueries({ queryKey }); onUpdated() },
    onError,
  })
  const reorderMutation = useMutation({
    mutationFn: (imageIds: string[]) => reorderProductImages(token, productId, imageIds),
    onSuccess: async () => { await queryClient.invalidateQueries({ queryKey }); onUpdated() },
    onError,
  })
  const altMutation = useMutation({
    mutationFn: (input: { imageId: string; altText: string }) => updateProductImageAltText(token, productId, input.imageId, input.altText),
    onSuccess: async () => { setEditingImageId(null); setEditingAlt(''); await queryClient.invalidateQueries({ queryKey }); onUpdated() },
    onError,
  })
  const imageURLs = usePrivateProductImageURLs(token, productId, images.data?.items ?? [])
  const editable = Boolean(productId) && productStatus !== 'ARCHIVED'
  const orderedImages = images.data?.items ?? []
  const orderPending = reorderMutation.isPending || altMutation.isPending || deleteMutation.isPending

  function removeImage(imageId: string, imageAlt: string) {
    confirmThen(confirm, {
      title: `删除效果图「${imageAlt || productName}」？`,
      description: '公开详情页会立即移除这张图，无法撤销。',
      confirmLabel: '删除',
      tone: 'danger',
    }, () => deleteMutation.mutate(imageId))
  }

  // The API expects the full ordered id list, so a move is a swap plus one PUT.
  function moveImage(index: number, offset: number) {
    const target = index + offset
    if (target < 0 || target >= orderedImages.length) return
    const next = orderedImages.map((image) => image.id)
    const moved = next[index]
    next[index] = next[target]
    next[target] = moved
    reorderMutation.mutate(next)
  }

  function startEditImage(image: ProductImage) {
    setEditingImageId(image.id)
    setEditingAlt(image.alt_text ?? '')
  }

  function cancelEditImage() {
    setEditingImageId(null)
    setEditingAlt('')
  }

  function saveImageAlt() {
    if (!editingImageId) return
    altMutation.mutate({ imageId: editingImageId, altText: editingAlt })
  }

  return (
    <div className="stack-form compact-form">
      <div className="image-product-binding"><span>当前商品</span><strong>{productName || '请先选择商品'}</strong></div>
      <label htmlFor="product-preview-file">选择效果图片</label>
      <input id="product-preview-file" className="file-input" type="file" accept="image/jpeg,image/png" onChange={(event) => setFile(event.target.files?.[0] ?? null)} disabled={!editable} />
      <label htmlFor="product-preview-alt">图片说明 <span className="optional-label">可选</span></label>
      <input id="product-preview-alt" value={altText} onChange={(event) => setAltText(event.target.value)} maxLength={240} disabled={!editable} placeholder="例如：订单与下载页面预览" />
      <p className="field-note">支持 JPEG / PNG，单张最大 8 MB。草稿图仅在工作台预览，发布后才会公开展示。</p>
      <button className="button button-secondary" type="button" disabled={!editable || !file || uploadMutation.isPending} onClick={() => uploadMutation.mutate()}><ImagePlus size={16} />{uploadMutation.isPending ? '上传中…' : '添加效果图'}</button>
      {!productId ? <div className="empty-state">先从商品目录选择一个商品。</div> : images.isLoading ? <div className="empty-state">正在读取效果图…</div> : images.isError ? <StatusMessage>{images.error.message}</StatusMessage> : orderedImages.length ? (
        <div className="managed-image-grid">
          {orderedImages.map((image, index) => (
            <article className="managed-image" key={image.id}>
              {imageURLs[image.id] ? <img src={imageURLs[image.id]} alt={image.alt_text || productName} /> : <div className="managed-image-loading">读取中…</div>}
              <div className="managed-image-toolbar">
                {editingImageId === image.id ? (
                  <div className="managed-image-editor">
                    <input
                      className="managed-image-alt-input"
                      value={editingAlt}
                      maxLength={240}
                      autoFocus
                      disabled={altMutation.isPending}
                      aria-label="图片说明"
                      placeholder="例如：订单与下载页面预览"
                      onChange={(event) => setEditingAlt(event.target.value)}
                      onKeyDown={(event) => {
                        if (event.key === 'Enter') { event.preventDefault(); saveImageAlt() }
                        if (event.key === 'Escape') { event.preventDefault(); cancelEditImage() }
                      }}
                    />
                    <div className="managed-image-editor-actions">
                      <button className="button button-secondary button-small" type="button" disabled={altMutation.isPending} onClick={saveImageAlt}>{altMutation.isPending ? '保存中…' : '保存'}</button>
                      <button className="button button-secondary button-small" type="button" disabled={altMutation.isPending} onClick={cancelEditImage}>取消</button>
                    </div>
                  </div>
                ) : (
                  <>
                    <span className="managed-image-alt">{image.alt_text || productName}</span>
                    <div className="managed-image-actions">
                      <button className="icon-button icon-button--small" type="button" aria-label="上移" title="上移" disabled={!editable || orderPending || index === 0} onClick={() => moveImage(index, -1)}><ArrowUp size={14} aria-hidden="true" /></button>
                      <button className="icon-button icon-button--small" type="button" aria-label="下移" title="下移" disabled={!editable || orderPending || index === orderedImages.length - 1} onClick={() => moveImage(index, 1)}><ArrowDown size={14} aria-hidden="true" /></button>
                      <button className="icon-button icon-button--small" type="button" aria-label="编辑说明" title="编辑说明" disabled={!editable || orderPending} onClick={() => startEditImage(image)}><Pencil size={14} aria-hidden="true" /></button>
                      <button className="icon-button icon-button--small icon-button--danger" type="button" aria-label="删除效果图" title="删除效果图" disabled={!editable || deleteMutation.isPending} onClick={() => removeImage(image.id, image.alt_text)}><Trash2 size={14} aria-hidden="true" /></button>
                    </div>
                  </>
                )}
              </div>
            </article>
          ))}
        </div>
      ) : <div className="empty-state">此商品还没有效果图。</div>}
    </div>
  )
}
