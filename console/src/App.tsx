import { lazy, Suspense } from 'react'
import { Navigate, Route, Routes } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Server } from 'lucide-react'
import { BrandMark } from './components/BrandMark'
import { ConfirmProvider } from './components/ConfirmDialog'
import { ThemeControl } from './components/ThemeControl'
import { loadMeta, loadServiceHealth } from './lib/api'
import { OPERATOR_PATH } from './lib/routes'

const AdminPage = lazy(() => import('./features/admin/AdminPage').then((module) => ({ default: module.AdminPage })))
const AcceptInvitationPage = lazy(() => import('./features/admin/AcceptInvitationView').then((module) => ({ default: module.AcceptInvitationPage })))

// 构建元数据的版本可能已带 v 前缀，统一显示为 vX.Y.Z，避免 vv0.5.0；
// 未注入版本的开发构建保留后端原值 dev。
function displayVersion(version?: string) {
  if (!version) return ''
  if (version === 'dev') return 'dev'
  return version.startsWith('v') ? version : `v${version}`
}

export default function App() {
  const health = useQuery({ queryKey: ['console-service-health'], queryFn: loadServiceHealth, refetchInterval: 30_000, retry: false })
  // 顶栏版本只是展示增强：元数据请求失败时保留原有 API 连接状态，不显示版本。
  const meta = useQuery({ queryKey: ['console-meta'], queryFn: loadMeta, retry: false, staleTime: 5 * 60_000 })
  const apiVersion = displayVersion(meta.data?.version)

  return <ConfirmProvider><div className="console-shell">
    <SkipLink />
    <header className="console-topbar">
      <div className="console-brand"><BrandMark /><span>运营控制台</span></div>
      <div className="console-runtime">
        <span className={health.isError ? 'is-offline' : ''}><Server size={14} aria-hidden="true" />{health.isLoading ? '正在连接 API' : health.isError ? 'API 连接异常' : 'API 已连接'}</span>
        {apiVersion && <span className="console-api-version" title={`当前 API 版本 ${apiVersion}`} aria-label={`当前 API 版本 ${apiVersion}`}>API {apiVersion}</span>}
        <ThemeControl storageKey="nover.console.theme" />
      </div>
    </header>
    <main className="console-content" id="main" tabIndex={-1}>
      <Suspense fallback={<div className="loading-line">正在打开运营控制台…</div>}>
        <Routes>
          <Route path={`${OPERATOR_PATH}/accept`} element={<AcceptInvitationPage />} />
          <Route path={OPERATOR_PATH} element={<AdminPage />} />
          <Route path="/" element={<Navigate to={OPERATOR_PATH} replace />} />
          <Route path="*" element={<Navigate to={OPERATOR_PATH} replace />} />
        </Routes>
      </Suspense>
    </main>
  </div></ConfirmProvider>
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
