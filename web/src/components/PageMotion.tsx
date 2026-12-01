import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { useLocation } from 'react-router-dom'
import { gsap } from 'gsap'

export function PageMotion({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  const { pathname } = useLocation()

  useLayoutEffect(() => {
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    const element = ref.current
    const viewTransition = document.documentElement.classList.contains('nover-view-transitioning')
    if (!element || reduced || viewTransition) return
    const tween = gsap.fromTo(
      element,
      { autoAlpha: 0, y: 9 },
      { autoAlpha: 1, y: 0, duration: 0.38, ease: 'power3.out', overwrite: 'auto' },
    )
    return () => { tween.kill() }
  }, [pathname])

  return <div ref={ref} className="page-motion">{children}</div>
}
