import { Suspense, useEffect, useRef } from 'react'
import { NavLink, Route, Routes, useLocation, useNavigate, useNavigationType } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { UserPlus } from 'lucide-react'
import { BrandMark } from './components/BrandMark'
import { PageMotion } from './components/PageMotion'
import { RouteLoading, ProductDetailSkeleton } from './components/Skeleton'
import { ThemeControl } from './components/ThemeControl'
import { DeliveryPage } from './features/delivery/DeliveryPage'
import { RedeemPage } from './features/redeem/RedeemPage'
import { loadMeta, loadServiceHealth } from './lib/api'
import { JoinPage, preloadJoinPage, ProductDetailPage } from './lib/preload'
import { resetPageSeo, setPageSeo, setStructuredData } from './lib/seo'
import { runViewTransition } from './lib/viewTransition'

// 路由级元数据：首页与加入页各自有一套文案，其余页面回到站点默认。
// 商品详情由 ProductDetailPage 自己维护，这里跳过，避免路由 effect 覆盖商品的标题。
const HOME_SEO = {
  title: '探索数字，发现更多可能 · 知屿 NOVER',
  description: '知屿是一个安静、可靠的数字产品空间。我们把独立软件、源码与创意资源整理成清晰的交付体验。',
}

const JOIN_SEO = {
  title: '加入我们 · 知屿 NOVER',
  description: '提交团队与业务信息，申请属于你的 NOVER 数字交付空间；审核通过后可管理商品、兑换码与私有文件交付。',
}

const HOME_PATH = /^\/spaces\/[^/]+\/?$/
const PRODUCT_DETAIL_PATH = /\/products\/[^/]+\/?$/

// 构建元数据里的版本可能带或不带前缀 v，统一显示为 vX.Y.Z，避免出现 vv0.5.0；
// 未注入版本的开发构建保留后端原值 dev，不强行加 v 前缀。
function displayVersion(version?: string) {
  if (!version) return ''
  if (version === 'dev') return 'dev'
  return version.startsWith('v') ? version : `v${version}`
}

function Shell() {
  const navigate = useNavigate()
  const location = useLocation()
  const navigationType = useNavigationType()
  const scrollPositions = useRef(new Map<string, number>())
  const health = useQuery({ queryKey: ['service-health'], queryFn: loadServiceHealth, refetchInterval: 30_000, retry: false })
  // 版本信息只做展示增强：请求失败或字段缺失时页脚保持原样，绝不阻塞页面。
  const meta = useQuery({ queryKey: ['meta'], queryFn: loadMeta, retry: false, staleTime: 5 * 60_000 })
  const version = displayVersion(meta.data?.version)
  const deliveryToken = sessionStorage.getItem('nover.deliveryToken') ?? ''
  const currentPath = location.pathname
  const hasIncomingCode = new URLSearchParams(location.search).has('code')

  useEffect(() => {
    // 已打开交付页的买家仍可能点新的兑换链接：带 code 时不要自动跳回旧交付。
    if (deliveryToken && currentPath === '/' && !hasIncomingCode) navigate('/delivery', { replace: true })
  }, [currentPath, deliveryToken, hasIncomingCode, navigate])

  const isProductDetail = PRODUCT_DETAIL_PATH.test(currentPath)

  useEffect(() => {
    // 详情页自己维护商品元数据；这里跳过，否则路由 effect 会晚一步把标题改回站点默认。
    if (isProductDetail) return
    if (currentPath === '/join') {
      setPageSeo(JOIN_SEO)
      setStructuredData(null)
      return
    }
    if (currentPath === '/' || HOME_PATH.test(currentPath)) {
      setPageSeo(HOME_SEO)
      setStructuredData(null)
      return
    }
    resetPageSeo()
  }, [currentPath, isProductDetail])

  useEffect(() => {
    const key = location.key
    const savePosition = () => scrollPositions.current.set(key, window.scrollY)
    window.addEventListener('scroll', savePosition, { passive: true })
    return () => window.removeEventListener('scroll', savePosition)
  }, [location.key])

  useEffect(() => {
    if (navigationType === 'POP') {
      const saved = scrollPositions.current.get(location.key)
      if (saved !== undefined) requestAnimationFrame(() => window.scrollTo({ top: saved, left: 0, behavior: 'auto' }))
      return
    }
    if (location.hash) {
      const id = location.hash.slice(1)
      const reveal = (attempt = 8) => {
        const target = document.getElementById(id)
        if (target) target.scrollIntoView({ block: 'start' })
        else if (attempt > 0) window.setTimeout(() => reveal(attempt - 1), 50)
      }
      requestAnimationFrame(() => reveal())
      return
    }
    window.scrollTo({ top: 0, left: 0, behavior: 'auto' })
  }, [location.key, location.hash, navigationType])

  useEffect(() => {
    // Capture internal link clicks before React Router handles them, so route changes
    // can run inside a View Transition while external/download links keep native behavior.
    function handleClick(event: MouseEvent) {
      if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      const target = event.target
      if (!(target instanceof Element)) return
      const anchor = target.closest('a')
      if (!anchor || anchor.target === '_blank' || anchor.hasAttribute('download')) return
      const href = anchor.getAttribute('href')
      if (!href || href.startsWith('#') || href.startsWith('mailto:') || href.startsWith('tel:')) return
      const url = new URL(anchor.href, window.location.href)
      if (url.origin !== window.location.origin || url.pathname.startsWith('/api/')) return
      if (url.pathname === location.pathname && url.search === location.search) return
      event.preventDefault()
      runViewTransition(() => {
        navigate(url.pathname + url.search + url.hash)
        if (!url.hash) window.scrollTo({ top: 0, left: 0, behavior: 'auto' })
      })
    }
    document.addEventListener('click', handleClick, true)
    return () => document.removeEventListener('click', handleClick, true)
  }, [navigate, location.pathname, location.search])

  function logout() {
    sessionStorage.removeItem('nover.deliveryToken')
    navigate('/', { replace: true })
  }

  return (
    <div className="app-shell">
      <SkipLink />
      <header className="topbar">
        <NavLink to={currentPath.startsWith('/spaces/') ? `/spaces/${currentPath.split('/')[2]}` : '/'} className="brand-link" aria-label="NOVER 首页"><BrandMark /></NavLink>
        <nav className="top-navigation" aria-label="主导航">
          <NavLink to={currentPath.startsWith('/spaces/') ? `/spaces/${currentPath.split('/')[2]}` : '/'} end className={({ isActive }) => `nav-link ${isActive ? 'is-active' : ''}`}>交付门户</NavLink>
        </nav>
        <NavLink to="/join" onPointerEnter={preloadJoinPage} onFocus={preloadJoinPage} className={({ isActive }) => `join-link ${isActive ? 'is-active' : ''}`}><UserPlus size={15} aria-hidden="true" /><span>加入我们</span></NavLink>
        <ThemeControl storageKey="nover.theme" />
      </header>
      <main className="main-content" id="main" tabIndex={-1}>
        <PageMotion>
          <Suspense fallback={<RouteLoading />}>
            <Routes>
              <Route path="/" element={<RedeemPage />} />
              <Route path="/spaces/:spaceSlug" element={<RedeemPage />} />
              <Route path="/delivery" element={<DeliveryPage token={deliveryToken} onLogout={logout} />} />
              <Route path="/products/:productID" element={<Suspense fallback={<ProductDetailSkeleton />}><ProductDetailPage /></Suspense>} />
              <Route path="/spaces/:spaceSlug/products/:productID" element={<Suspense fallback={<ProductDetailSkeleton />}><ProductDetailPage /></Suspense>} />
              <Route path="/join" element={<JoinPage />} />
              <Route path="*" element={<RedeemPage />} />
            </Routes>
          </Suspense>
        </PageMotion>
      </main>
      <footer className="site-footer">
        <div><span>© {new Date().getFullYear()} NOVER</span><span className="footer-dot" /><span>探索数字，发现更多可能。</span></div>
        <span className="footer-runtime">
          <span className={`footer-status ${health.isError ? 'footer-status--offline' : ''}`}><i />{health.isLoading ? '正在连接' : health.isError ? '服务暂不可用' : '交付服务在线'}</span>
          {version && <span className="footer-version" title={`当前交付版本 ${version}`} aria-label={`当前交付版本 ${version}`}>{version}</span>}
        </span>
      </footer>
    </div>
  )
}

function SkipLink() {
  return (
    <a
      className="skip-link"
      href="#main"
      onClick={(event) => {
        event.preventDefault()
        const main = document.getElementById('main')
        main?.focus()
        main?.scrollIntoView({ block: 'start' })
      }}
    >
      跳到主要内容
    </a>
  )
}

export default function App() {
  return <Shell />
}
