import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, X } from 'lucide-react'

export type ConfirmTone = 'default' | 'danger'

export type ConfirmOptions = {
  title: string
  description?: string
  /** 额外的影响范围说明，逐条列出；用于“会失去什么”而不是重复标题。 */
  details?: string[]
  confirmLabel?: string
  cancelLabel?: string
  tone?: ConfirmTone
}

type ConfirmState = ConfirmOptions & { resolve: (value: boolean) => void }

const ConfirmContext = createContext<((options: ConfirmOptions) => Promise<boolean>) | null>(null)

/**
 * 统一的破坏性操作确认：替代 window.confirm。
 * 原生 confirm 在不同浏览器里样式、焦点与移动端表现都不一致，也无法说明影响范围；
 * 这里用可控弹层承载“标题 + 影响 + 确认/取消”，并保留 Esc、遮罩点击与焦点归还。
 */
export function useConfirm() {
  const context = useContext(ConfirmContext)
  if (!context) throw new Error('useConfirm 必须在 ConfirmProvider 内使用。')
  return context
}

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<ConfirmState | null>(null)
  const triggerRef = useRef<HTMLElement | null>(null)
  const cancelRef = useRef<HTMLButtonElement | null>(null)
  const confirmRef = useRef<HTMLButtonElement | null>(null)

  const confirm = useCallback((options: ConfirmOptions) => {
    triggerRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    return new Promise<boolean>((resolve) => {
      setState({ ...options, resolve })
    })
  }, [])

  const close = useCallback((value: boolean) => {
    setState((current) => {
      current?.resolve(value)
      return null
    })
    // 焦点回到触发按钮，键盘用户不会掉回页面顶部。
    requestAnimationFrame(() => triggerRef.current?.focus())
  }, [])

  useEffect(() => {
    if (!state) return
    // 危险操作把初始焦点放在“取消”上：误按 Enter 不会直接撤销或删除。
    const initial = state.tone === 'danger' ? cancelRef.current : confirmRef.current
    initial?.focus()
  }, [state])

  useEffect(() => {
    if (!state) return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        close(false)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [state, close])

  return (
    <ConfirmContext.Provider value={confirm}>
      {children}
      {state && createPortal(
        <div
          className="confirm-overlay"
          role="presentation"
          onMouseDown={(event) => { if (event.target === event.currentTarget) close(false) }}
        >
          <div className="confirm-dialog" role="alertdialog" aria-modal="true" aria-labelledby="confirm-title" aria-describedby={state.description ? 'confirm-description' : undefined}>
            <div className="confirm-head">
              <span className={`confirm-icon${state.tone === 'danger' ? ' is-danger' : ''}`} aria-hidden="true">
                <AlertTriangle size={18} />
              </span>
              <h2 id="confirm-title">{state.title}</h2>
              <button type="button" className="icon-button icon-button--small" aria-label="取消并关闭" onClick={() => close(false)}><X size={15} aria-hidden="true" /></button>
            </div>
            {state.description && <p id="confirm-description" className="confirm-description">{state.description}</p>}
            {state.details?.length ? <ul className="confirm-details">{state.details.map((item) => <li key={item}>{item}</li>)}</ul> : null}
            <div className="confirm-actions">
              <button ref={cancelRef} type="button" className="button button-secondary" onClick={() => close(false)}>{state.cancelLabel ?? '取消'}</button>
              <button ref={confirmRef} type="button" className={`button ${state.tone === 'danger' ? 'confirm-danger' : 'button-primary'}`} onClick={() => close(true)}>{state.confirmLabel ?? '确认'}</button>
            </div>
          </div>
        </div>,
        document.body,
      )}
    </ConfirmContext.Provider>
  )
}
