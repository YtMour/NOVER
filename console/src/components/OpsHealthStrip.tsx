import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, Clock3, HardDrive, Send, ScrollText } from 'lucide-react'
import { loadOpsHealthSnapshot, storageHealth, storageWarning } from '../lib/apiHealth'

// 运营健康条（v0.10.0，存储警示 v0.11.0）：一个聚合端点驱动顶部告警，点击直接进入已过滤页面。
// 存储只在超出软配额时占用一个警示位；读不到用量时只在中性提示区说明，不抢占警示位。
export function OpsHealthStrip({ token, can, onNavigate }: { token: string; can: (permission: string) => boolean; onNavigate: (view: string) => void }) {
  const enabled = token.length > 0 && can('activity.read')
  const health = useQuery({ queryKey: ['ops-health', token], queryFn: () => loadOpsHealthSnapshot(token), enabled, retry: false, refetchInterval: 60_000 })

  if (!enabled || health.isLoading || health.isError || !health.data) return null
  const data = health.data
  const deliveryIssues = data.failed_webhooks + data.dead_webhooks
  const ticketIssues = data.overdue_tickets + data.unresponded_first
  const exportIssues = data.failed_exports
  const storage = storageHealth(data)
  const storageWarningText = storageWarning(data)
  if (deliveryIssues + ticketIssues + exportIssues === 0 && !storageWarningText) {
    return (
      <div className="ops-health is-ok">
        <CheckCircle2 size={15} aria-hidden="true" />
        <span>运营状态正常</span>
        {data.active_exports > 0 && <span className="muted">导出进行中 {data.active_exports}</span>}
      </div>
    )
  }
  return (
    <div className="ops-health" role="status" aria-label="运营健康告警">
      <AlertTriangle size={15} aria-hidden="true" />
      {deliveryIssues > 0 && <button type="button" onClick={() => onNavigate('webhooks')}><Send size={13} />投递异常 {deliveryIssues}</button>}
      {exportIssues > 0 && <button type="button" onClick={() => onNavigate('audit')}><ScrollText size={13} />导出失败 {exportIssues}</button>}
      {ticketIssues > 0 && <button type="button" onClick={() => onNavigate('support')}><Clock3 size={13} />工单超时 {ticketIssues}</button>}
      {storageWarningText && <button type="button" className="status-pill" title="在部署设置里确认存储卷容量并扩容或清理" onClick={() => onNavigate('settings')}><HardDrive size={13} aria-hidden="true" />{storageWarningText}</button>}
      {storage.unreadable && <span className="muted">存储用量暂不可读</span>}
      {data.active_exports > 0 && <span className="muted">导出进行中 {data.active_exports}</span>}
    </div>
  )
}
