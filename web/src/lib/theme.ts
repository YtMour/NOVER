export type ThemePreference = 'system' | 'light' | 'dark'
export type ResolvedTheme = 'light' | 'dark'

export const THEME_OPTIONS: { value: ThemePreference; label: string; description: string }[] = [
  { value: 'system', label: '跟随系统', description: '随电脑外观自动切换' },
  { value: 'light', label: '浅色', description: '始终使用暖白界面' },
  { value: 'dark', label: '深色', description: '始终使用深色界面' },
]

const DARK_QUERY = '(prefers-color-scheme: dark)'

export function readThemePreference(storageKey: string): ThemePreference {
  try {
    const saved = localStorage.getItem(storageKey)
    if (saved === 'system' || saved === 'light' || saved === 'dark') return saved
  } catch {
    // 隐私模式下 localStorage 可能不可用，回落到跟随系统。
  }
  return 'system'
}

export function resolveTheme(preference: ThemePreference): ResolvedTheme {
  if (preference === 'light' || preference === 'dark') return preference
  return window.matchMedia(DARK_QUERY).matches ? 'dark' : 'light'
}

export function applyTheme(preference: ThemePreference, storageKey: string) {
  const resolved = resolveTheme(preference)
  const root = document.documentElement
  root.dataset.theme = resolved
  root.dataset.themePreference = preference
  root.style.colorScheme = resolved
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', resolved === 'dark' ? '#111516' : '#f6f6f3')
  try {
    localStorage.setItem(storageKey, preference)
  } catch {
    // 保存失败只影响下次打开时的偏好，不阻断当前切换。
  }
}

let transitionTimer: number | undefined

export function applyThemeWithTransition(preference: ThemePreference, storageKey: string) {
  const root = document.documentElement
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  if (!reduced) {
    root.classList.add('theme-transitioning')
    window.clearTimeout(transitionTimer)
    transitionTimer = window.setTimeout(() => root.classList.remove('theme-transitioning'), 460)
  }
  applyTheme(preference, storageKey)
}
