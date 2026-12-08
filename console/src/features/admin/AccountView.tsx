import { useEffect, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRound, LockKeyhole, MonitorSmartphone, RefreshCw, Save, ShieldCheck, Smartphone } from 'lucide-react'
import { SkeletonLines } from '../../components/Skeleton'
import { StatusMessage } from '../../components/StatusMessage'
import { useConfirm } from '../../components/ConfirmDialog'
import { useToast } from '../../components/Toast'
import { confirmThen } from '../../lib/confirmThen'
import { changeOperatorPassword, loadOperatorSession, loadOperatorSessions, revokeOperatorSessionById, revokeOtherOperatorSessions } from '../../lib/api'
import { loadTenantSecuritySettings, saveTenantSecuritySettings } from '../../lib/apiSecurity'
import { describeError } from '../../lib/errors'
import { MfaCard } from './MfaCard'

export function AccountView({ token }: { token: string }) {
  const confirm = useConfirm()
  const queryClient = useQueryClient()
  const toast = useToast()
  const sessions = useQuery({ queryKey: ['operator-sessions', token], queryFn: () => loadOperatorSessions(token), retry: false })
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [formError, setFormError] = useState('')

  async function reloadSessions() {
    await queryClient.invalidateQueries({ queryKey: ['operator-sessions', token] })
  }

  const passwordMutation = useMutation({
    mutationFn: () => changeOperatorPassword(token, currentPassword, newPassword),
    onSuccess: async () => {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setFormError('')
      toast.success('密码已更新，其他设备已下线。')
      await reloadSessions()
    },
    onError: (error) => {
      setFormError('')
      toast.error(describeError(error))
    },
  })

  const revokeMutation = useMutation({
    mutationFn: (sessionId: string) => revokeOperatorSessionById(token, sessionId),
    onSuccess: async () => {
      setFormError('')
      toast.success('该设备的登录会话已撤销。')
      await reloadSessions()
    },
    onError: (error) => {
      setFormError('')
      toast.error(describeError(error))
    },
  })

  const revokeOthersMutation = useMutation({
    mutationFn: () => revokeOtherOperatorSessions(token),
    onSuccess: async ({ revoked }) => {
      setFormError('')
      toast.success(`已撤销 ${revoked} 个其他设备会话。`)
      await reloadSessions()
    },
    onError: (error) => {
      setFormError('')
      toast.error(describeError(error))
    },
  })

  function submitPassword(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (newPassword.length < 8) {
      setFormError('新密码至少 8 位。')
      return
    }
    if (newPassword !== confirmPassword) {
      setFormError('两次输入的新密码不一致。')
      return
    }
    if (newPassword === currentPassword) {
      setFormError('新密码不能与当前密码相同。')
      return
    }
    setFormError('')
    passwordMutation.mutate()
  }

  const items = sessions.data?.items ?? []
  const currentSessionId = sessions.data?.current_session_id
  const isCurrentSession = (sessionId: string, current: boolean) => current || (currentSessionId ? sessionId === currentSessionId : false)
  const otherSessions = items.filter((item) => !isCurrentSession(item.id, item.current))

  return <section className="account-view">
    <div className="overview-heading"><div><span className="section-kicker">ACCOUNT SECURITY</span><h2>账户与安全</h2></div><span>{sessions.isLoading ? '正在同步会话' : `${items.length} 个活跃会话`}</span></div>
    <div className="member-security-banner"><ShieldCheck size={19} /><div><strong>修改密码会立即下线其他设备</strong><span>会话列表展示当前账号在各设备上的登录记录。撤销会话会立即让其访问令牌失效；密码更新后所有其他设备的会话会被清理。建议同时启用两步验证。</span></div></div>
    {formError && <StatusMessage>{formError}</StatusMessage>}
    <div className="account-grid">
      <section className="admin-section account-card">
        <div className="admin-section-heading"><div className="tool-icon tool-icon--blue"><KeyRound size={18} /></div><div><span className="section-kicker">PASSWORD</span><h2>修改登录密码</h2></div></div>
        <form className="stack-form compact-form" onSubmit={submitPassword}>
          <label htmlFor="account-current-password">当前密码</label>
          <input id="account-current-password" type="password" autoComplete="current-password" value={currentPassword} onChange={(event) => setCurrentPassword(event.target.value)} maxLength={200} required />
          <label htmlFor="account-new-password">新密码</label>
          <input id="account-new-password" type="password" autoComplete="new-password" value={newPassword} onChange={(event) => setNewPassword(event.target.value)} minLength={8} maxLength={200} required />
          <label htmlFor="account-confirm-password">确认新密码</label>
          <input id="account-confirm-password" type="password" autoComplete="new-password" value={confirmPassword} onChange={(event) => setConfirmPassword(event.target.value)} minLength={8} maxLength={200} required />
          <p className="field-note">新密码至少 8 位，建议混合大小写、数字与符号。修改成功后其他设备会立即退出登录。</p>
          <button className="button button-primary" type="submit" disabled={passwordMutation.isPending}><LockKeyhole size={15} />{passwordMutation.isPending ? '更新中…' : '更新密码'}</button>
        </form>
      </section>

      <section className="admin-section account-card">
        <div className="admin-section-heading"><div className="tool-icon tool-icon--amber"><MonitorSmartphone size={18} /></div><div><span className="section-kicker">DEVICE SESSIONS</span><h2>登录设备与会话</h2></div><button className="text-icon-button account-refresh" title="刷新会话" onClick={() => void sessions.refetch()}><RefreshCw size={14} />刷新</button></div>
        {sessions.isError && <StatusMessage>{describeError(sessions.error)}</StatusMessage>}
        {sessions.isLoading ? <div className="empty-state">正在读取会话…</div> : items.length ? <div className="session-list">{items.map((item) => {
          const current = isCurrentSession(item.id, item.current)
          return <article className="session-row" key={item.id}>
            <span className="session-device"><Smartphone size={16} aria-hidden="true" /></span>
            <div className="session-meta"><strong>{item.tenant_name || '当前空间'}{current && <span className="session-current-badge">当前设备</span>}</strong><span>登录于 {formatTime(item.created_at)} · 最近活动 {formatTime(item.last_seen_at)}</span><span>有效期至 {formatTime(item.expires_at)}</span></div>
            <div className="session-actions">{current ? <span className="session-locked-label">当前会话</span> : <button className="button button-secondary button-small" type="button" disabled={revokeMutation.isPending} onClick={() => confirmThen(confirm, { title: '撤销该设备的登录会话？', description: '该设备需要重新登录才能继续操作。', confirmLabel: '撤销会话', tone: 'danger' }, () => revokeMutation.mutate(item.id))}>撤销</button>}</div>
          </article>
        })}</div> : <div className="empty-state">没有读取到活跃会话。</div>}
        <div className="session-footer">
          <button className="button button-secondary" type="button" disabled={!otherSessions.length || revokeOthersMutation.isPending} onClick={() => confirmThen(confirm, { title: '撤销其他设备的全部会话？', description: '除当前设备外，其他设备都需要重新登录。', confirmLabel: '全部撤销', tone: 'danger' }, () => revokeOthersMutation.mutate())}><MonitorSmartphone size={15} />{revokeOthersMutation.isPending ? '撤销中…' : `撤销其他设备（${otherSessions.length}）`}</button>
        </div>
      </section>
    </div>
    <MfaCard token={token} />
    <TenantSecurityCard token={token} />
  </section>
}

// 空间级「强制两步验证」开关（v0.8.0）。读取需要 settings.read，写入需要
// settings.manage；没有读取权限时整卡隐藏，避免展示一条必然 403 的入口。
function TenantSecurityCard({ token }: { token: string }) {
  const confirm = useConfirm()
  const queryClient = useQueryClient()
  const toast = useToast()
  const session = useQuery({ queryKey: ['operator-session', token], queryFn: () => loadOperatorSession(token), retry: false })
  const canRead = session.data?.permissions.includes('settings.read') ?? false
  const canManage = session.data?.permissions.includes('settings.manage') ?? false
  const settings = useQuery({ queryKey: ['tenant-security', token], queryFn: () => loadTenantSecuritySettings(token), enabled: canRead, retry: false })
  const [draft, setDraft] = useState<boolean | null>(null)

  useEffect(() => {
    if (settings.data) setDraft(settings.data.require_mfa)
  }, [settings.data])

  const mutation = useMutation({
    mutationFn: (requireMfa: boolean) => saveTenantSecuritySettings(token, requireMfa),
    onSuccess: async (result) => {
      setDraft(result.require_mfa)
      toast.success(result.require_mfa ? '已开启强制两步验证：未配置 MFA 的成员将无法登录。' : '已关闭强制两步验证。')
      await queryClient.invalidateQueries({ queryKey: ['tenant-security', token] })
    },
    onError: (error) => {
      // 保存失败时把开关拨回服务端已知状态，避免界面显示与后端不一致。
      setDraft(settings.data?.require_mfa ?? null)
      toast.error(describeError(error))
    },
  })

  if (!canRead) return null

  const persisted = settings.data?.require_mfa ?? false
  const selfEnrolled = settings.data?.mfa_enabled ?? false
  const dirty = draft !== null && draft !== persisted

  async function save() {
    if (draft === null || !canManage) return
    if (draft) {
      const accepted = await confirm({
        title: '对该空间强制启用两步验证？',
        description: '尚未配置 MFA 的成员将无法登录，直到他们完成启用。',
        details: ['已启用 MFA 的成员不受影响', '关闭强制后恢复原登录方式'],
        confirmLabel: '强制启用',
        tone: 'danger',
      })
      if (!accepted) return
    }
    mutation.mutate(draft)
  }

  return <section className="admin-section account-card tenant-security-card">
    <div className="admin-section-heading">
      <div className="tool-icon tool-icon--amber"><ShieldCheck size={18} /></div>
      <div><span className="section-kicker">SPACE POLICY</span><h2>强制两步验证</h2></div>
      <button className="text-icon-button account-refresh" title="刷新安全设置" onClick={() => void settings.refetch()} disabled={settings.isFetching}><RefreshCw size={14} />刷新</button>
    </div>
    {settings.isError && <StatusMessage>{describeError(settings.error)}</StatusMessage>}
    {settings.isLoading ? <SkeletonLines lines={2} label="正在读取空间安全设置" /> : settings.data && draft !== null ? <div className="tenant-security-panel">
      <label className="tenant-security-toggle">
        <input
          type="checkbox"
          role="switch"
          checked={draft}
          disabled={!canManage || mutation.isPending}
          aria-describedby="tenant-security-note"
          onChange={(event) => setDraft(event.target.checked)}
        />
        <span><strong>要求本空间成员启用两步验证（MFA）</strong><small>{draft ? '已开启：未启用 MFA 的成员登录会返回 403 mfa_enrollment_required，不创建会话。' : '已关闭：成员可以只凭密码登录；已启用 MFA 的成员仍走两步挑战。'}</small></span>
      </label>
      <p className="field-note" id="tenant-security-note">开启后，本空间中尚未配置两步验证的成员将无法登录，需要先由他们完成 MFA 设置。开启前当前操作者本人必须已启用 MFA，否则保存会返回 409 mfa_required_self。{!selfEnrolled && draft ? ' 你本人还没有启用两步验证，请先在上面的两步验证卡片完成设置。' : ''}</p>
      {!canManage && <StatusMessage kind="info">当前账号只有读取权限（settings.read），无法修改强制两步验证。</StatusMessage>}
      {canManage && <button className="button button-primary" type="button" disabled={!dirty || mutation.isPending} onClick={() => void save()}><Save size={15} />{mutation.isPending ? '保存中…' : '保存安全设置'}</button>}
    </div> : null}
  </section>
}

function formatTime(value: string) {
  if (!value) return '未知'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN')
}
