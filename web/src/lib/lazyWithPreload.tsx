import type { ComponentProps, ComponentType } from 'react'

/**
 * React.lazy 的预加载版本：模块加载完成后直接同步渲染，避免“已经 import 过但
 * React.lazy 仍在 Suspense 里等一帧”的骨架闪烁。
 */
export function lazyWithPreload<T extends ComponentType<any>>(loader: () => Promise<{ default: T }>) {
  let Component: T | null = null
  let promise: Promise<void> | null = null

  function load() {
    if (!promise) {
      promise = loader()
        .then((module) => {
          Component = module.default
        })
        .catch((error) => {
          promise = null
          throw error
        })
    }
    return promise
  }

  function LazyComponent(props: ComponentProps<T>) {
    if (!Component) throw load()
    return <Component {...props} />
  }

  return {
    Component: LazyComponent,
    preload: () => {
      void load()
    },
  }
}
