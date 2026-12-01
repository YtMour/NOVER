import { useEffect, useRef, useState } from 'react'
import { Check, Monitor, Moon, Sun } from 'lucide-react'
import { applyTheme, applyThemeWithTransition, readThemePreference, THEME_OPTIONS, type ThemePreference } from '../lib/theme'

export function ThemeControl({ storageKey }: { storageKey: string }) {
  const [preference, setPreference] = useState<ThemePreference>(() => readThemePreference(storageKey))
  const [open, setOpen] = useState(false)
  const rootRef = useRef<HTMLDivElement>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    applyTheme(readThemePreference(storageKey), storageKey)
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    function onSystemChange() {
      if (readThemePreference(storageKey) === 'system') {
        setPreference('system')
        applyThemeWithTransition('system', storageKey)
      }
    }
    function onStorage(event: StorageEvent) {
      if (event.key !== storageKey) return
      const next = readThemePreference(storageKey)
      setPreference(next)
      applyTheme(next, storageKey)
    }
    media.addEventListener('change', onSystemChange)
    window.addEventListener('storage', onStorage)
    return () => {
      media.removeEventListener('change', onSystemChange)
      window.removeEventListener('storage', onStorage)
    }
  }, [storageKey])

  useEffect(() => {
    if (!open) return
    function onPointerDown(event: PointerEvent) {
      if (!rootRef.current?.contains(event.target as Node)) setOpen(false)
    }
    function onKeyDown(event: KeyboardEvent) {
      if (event.key !== 'Escape') return
      setOpen(false)
      buttonRef.current?.focus()
    }
    window.addEventListener('pointerdown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
      window.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [open])

  function choose(next: ThemePreference) {
    setPreference(next)
    applyThemeWithTransition(next, storageKey)
    setOpen(false)
    buttonRef.current?.focus()
  }

  const ActiveIcon = preference === 'system' ? Monitor : preference === 'dark' ? Moon : Sun
  const activeLabel = THEME_OPTIONS.find((option) => option.value === preference)?.label ?? '跟随系统'

  return <div className="theme-control" ref={rootRef}>
    <button
      ref={buttonRef}
      className="theme-toggle"
      type="button"
      aria-label={`外观：${activeLabel}`}
      aria-expanded={open}
      title={`外观：${activeLabel}`}
      onClick={() => setOpen((current) => !current)}
    >
      <span className="theme-toggle-icon" key={preference}><ActiveIcon size={17} aria-hidden="true" /></span>
    </button>
    {open && <div className="theme-menu" role="radiogroup" aria-label="外观模式">
      <span className="theme-menu-title">外观</span>
      {THEME_OPTIONS.map((option) => {
        const Icon = option.value === 'system' ? Monitor : option.value === 'dark' ? Moon : Sun
        const checked = option.value === preference
        return <button
          key={option.value}
          type="button"
          role="radio"
          aria-checked={checked}
          className={checked ? 'is-selected' : ''}
          onClick={() => choose(option.value)}
        >
          <Icon size={15} aria-hidden="true" />
          <span><strong>{option.label}</strong><small>{option.description}</small></span>
          {checked && <Check className="theme-menu-check" size={14} aria-hidden="true" />}
        </button>
      })}
    </div>}
  </div>
}
