import type { ConfirmOptions } from '../components/ConfirmDialog'

type ConfirmFn = (options: ConfirmOptions) => Promise<boolean>

/**
 * 事件处理器里的确认：按钮 onClick 本身不能是 async（返回 Promise 会被忽略），
 * 所以统一用这个包装，确认后执行动作。危险操作记得传 tone: 'danger'。
 */
export function confirmThen(confirm: ConfirmFn, options: ConfirmOptions, action: () => void) {
  void confirm(options).then((accepted) => {
    if (accepted) action()
  })
}
