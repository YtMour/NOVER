/**
 * 买家端页面元数据：title / description / Open Graph / canonical / JSON-LD。
 *
 * 首页、加入页、商品详情各自声明自己要的元数据，路由切换时互相覆盖。所有写入都是
 * 「先查后改」——同一组标签永远只有一份，重复调用（包括 React 严格模式下的双次
 * effect）只更新内容，不会叠加出第二份 og:title 或 canonical。
 * 离开页面时用 resetPageSeo() 与 setStructuredData(null) 把上一条商品的痕迹清掉。
 */

export const SITE_NAME = '知屿 NOVER'

/** 与 index.html 的静态 title 保持一致，作为没有专属元数据的页面默认值。 */
export const DEFAULT_TITLE = '知屿 NOVER · 数字交付空间'

export const DEFAULT_DESCRIPTION = '知屿 NOVER 数字内容交付空间：用兑换码领取私有文件，查看版本与更新。'

/** meta description 的字符上限；中文按字计，一个汉字算一个字符。 */
export const DESCRIPTION_MAX_LENGTH = 155

export type PageSeo = {
  title: string
  description?: string | null
  /** og:image：相对地址按当前页面 origin 补全。 */
  image?: string | null
  /** canonical 与 og:url：省略时用当前页面的 origin + pathname。 */
  url?: string | null
  ogType?: 'website' | 'product' | 'article'
}

/** 结构化数据只认自己插入的那一个 script，避免误删页面里其他 JSON-LD。 */
const STRUCTURED_DATA_SELECTOR = 'script[type="application/ld+json"][data-nover-seo]'

function currentPageURL() {
  return `${window.location.origin}${window.location.pathname}`
}

/** 把后端返回的相对图片地址补成绝对地址；已经是绝对地址时原样返回。 */
export function toAbsoluteURL(value?: string | null): string | null {
  const trimmed = value?.trim()
  if (!trimmed) return null
  try {
    return new URL(trimmed, window.location.href).href
  } catch {
    return null
  }
}

/** 折叠空白后按字符截断，超长时补省略号；空字符串返回空串。 */
export function clampText(value?: string | null, max = DESCRIPTION_MAX_LENGTH): string {
  const text = (value ?? '').replace(/\s+/g, ' ').trim()
  if (!text) return ''
  if (text.length <= max) return text
  return `${text.slice(0, Math.max(1, max - 1)).trimEnd()}…`
}

function upsertMeta(attribute: 'name' | 'property', key: string, content: string | null) {
  const selector = `meta[${attribute}="${key}"]`
  const existing = document.head.querySelector<HTMLMetaElement>(selector)
  if (!content) {
    existing?.remove()
    return
  }
  if (existing) {
    existing.setAttribute('content', content)
    return
  }
  const element = document.createElement('meta')
  element.setAttribute(attribute, key)
  element.setAttribute('content', content)
  element.setAttribute('data-nover-seo', 'page')
  document.head.appendChild(element)
}

function upsertCanonical(url: string) {
  const existing = document.head.querySelector<HTMLLinkElement>('link[rel="canonical"]')
  const element = existing ?? document.createElement('link')
  if (!existing) {
    element.setAttribute('rel', 'canonical')
    element.setAttribute('data-nover-seo', 'page')
    document.head.appendChild(element)
  }
  element.setAttribute('href', url)
}

/**
 * 写入当前页面的元数据。description 缺省时回落到站点默认描述，
 * image 为空时会移除 og:image，避免图片被删掉的商品继续沿用旧的分享图。
 */
export function setPageSeo({ title, description, image, url, ogType = 'website' }: PageSeo) {
  const pageURL = toAbsoluteURL(url) ?? currentPageURL()
  const descriptionText = clampText(description) || DEFAULT_DESCRIPTION
  const imageURL = toAbsoluteURL(image)

  document.title = title
  upsertMeta('name', 'description', descriptionText)
  upsertMeta('property', 'og:site_name', SITE_NAME)
  upsertMeta('property', 'og:title', title)
  upsertMeta('property', 'og:description', descriptionText)
  upsertMeta('property', 'og:type', ogType)
  upsertMeta('property', 'og:url', pageURL)
  upsertMeta('property', 'og:image', imageURL)
  upsertMeta('name', 'twitter:card', imageURL ? 'summary_large_image' : 'summary')
  upsertCanonical(pageURL)
}

/**
 * 更新页面级 JSON-LD。传 null 表示清空——切到没有结构化数据的页面时必须调用，
 * 否则浏览器与爬虫会继续看到上一条商品的 Product 数据。
 */
export function setStructuredData(data: unknown | null) {
  const existing = document.head.querySelector<HTMLScriptElement>(STRUCTURED_DATA_SELECTOR)
  if (!data) {
    existing?.remove()
    return
  }
  const script = existing ?? document.createElement('script')
  if (!existing) {
    script.setAttribute('type', 'application/ld+json')
    script.setAttribute('data-nover-seo', 'page')
    document.head.appendChild(script)
  }
  script.textContent = JSON.stringify(data)
}

/** 回到站点默认元数据，同时清掉上一条页面留下的结构化数据。 */
export function resetPageSeo() {
  setPageSeo({ title: DEFAULT_TITLE, description: DEFAULT_DESCRIPTION })
  setStructuredData(null)
}
