import { flushSync } from 'react-dom'

type ViewTransitionDocument = Document & {
  startViewTransition?: (callback: () => void) => { finished: Promise<void> }
}

let transitionActive = false

export function runViewTransition(update: () => void) {
  const doc = document as ViewTransitionDocument
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  if (!doc.startViewTransition || reduced || transitionActive) {
    update()
    return
  }
  transitionActive = true
  const root = document.documentElement
  root.classList.add('nover-view-transitioning')
  try {
    const transition = doc.startViewTransition(() => {
      flushSync(update)
    })
    void transition.finished.finally(() => {
      transitionActive = false
      root.classList.remove('nover-view-transitioning')
    })
  } catch {
    transitionActive = false
    root.classList.remove('nover-view-transitioning')
    update()
  }
}
