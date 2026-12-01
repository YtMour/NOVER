import type { ComponentProps, ComponentType } from 'react'

/** 预加载版本的 lazy：模块已就绪时直接同步渲染，避免 Suspense 多等一帧。 */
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
