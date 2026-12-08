import { useEffect } from 'react'
import { ArrowLeft } from 'lucide-react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams } from 'react-router-dom'
import { runViewTransition } from '../../lib/viewTransition'
import { StatusMessage } from '../../components/StatusMessage'
import { ProductDetailSkeleton } from '../../components/Skeleton'
import { ApiError, loadProductDetail } from '../../lib/api'
import {
  DEFAULT_DESCRIPTION,
  SITE_NAME,
  clampText,
  resetPageSeo,
  setPageSeo,
  setStructuredData,
  toAbsoluteURL,
} from '../../lib/seo'
import type { Product } from '../../types'
import { ProductDetailView } from './ProductDetailView'

function isProductNotFound(error: unknown) {
  return error instanceof ApiError && (error.code === 'product_not_found' || error.status === 404)
}

type BreadcrumbItem = { '@type': 'ListItem'; position: number; name: string; item: string }

/** 面包屑只描述公开目录层级：门户 → （商户空间）→ 当前商品。不带价格与订单信息。 */
function breadcrumbStructuredData(product: Product, canonical: string, spaceSlug?: string) {
  const origin = window.location.origin
  const items: BreadcrumbItem[] = [{ '@type': 'ListItem', position: 1, name: '交付门户', item: `${origin}/` }]
  if (spaceSlug) {
    items.push({
      '@type': 'ListItem',
      position: items.length + 1,
      name: product.tenant_name || spaceSlug,
      item: `${origin}/spaces/${encodeURIComponent(spaceSlug)}`,
    })
  }
  items.push({ '@type': 'ListItem', position: items.length + 1, name: product.name || '商品详情', item: canonical })
  return { '@type': 'BreadcrumbList', itemListElement: items }
}

/**
 * Product 结构化数据：名称、简介、效果图与目录层级。
 * 商城语义（价格、库存、评分）不在 NOVER 的公开信息范围内，所以一个都不写。
 */
function productStructuredData(product: Product, canonical: string, description: string, image: string | null, spaceSlug?: string) {
  const schema: Record<string, unknown> = {
    '@type': 'Product',
    '@id': `${canonical}#product`,
    url: canonical,
    name: product.name || '商品详情',
    description,
    sku: product.id,
    brand: { '@type': 'Brand', name: SITE_NAME },
  }
  if (image) schema.image = [image]
  return {
    '@context': 'https://schema.org',
    '@graph': [schema, breadcrumbStructuredData(product, canonical, spaceSlug)],
  }
}

export function ProductDetailPage() {
  const { productID = '', spaceSlug } = useParams()
  const navigate = useNavigate()
  const detail = useQuery({
    queryKey: ['product-detail', spaceSlug ?? null, productID],
    queryFn: () => loadProductDetail(productID, spaceSlug),
    enabled: productID.length > 0,
    staleTime: 60_000,
    // 404 是确定性的“已下架/不存在”，无需重试；其他错误保留一次重试。
    retry: (failureCount, error) => !isProductNotFound(error) && failureCount < 2,
  })

  const product = detail.data

  useEffect(() => {
    // 加载中与 404 都退回站点默认：宁可暂时没有商品标题，也不能让上一条商品的
    // title、og:image 或 JSON-LD 留在新页面上。
    if (!product) {
      resetPageSeo()
      return
    }
    const canonical = `${window.location.origin}${window.location.pathname}`
    const description = clampText(product.description) || DEFAULT_DESCRIPTION
    const image = toAbsoluteURL(product.images?.[0]?.url)
    setPageSeo({
      title: `${product.name || '商品详情'} · ${SITE_NAME}`,
      description,
      image,
      url: canonical,
      ogType: 'product',
    })
    setStructuredData(productStructuredData(product, canonical, description, image, spaceSlug))
  }, [product, spaceSlug])

  const catalogTo = spaceSlug ? `/spaces/${spaceSlug}` : '/'

  if (detail.isLoading) return <ProductDetailSkeleton />
  if (detail.isError && !isProductNotFound(detail.error)) return <section className="product-detail-state surface-panel"><StatusMessage kind="info">商品详情暂时没有响应，请稍后重试。</StatusMessage><button className="button button-secondary" onClick={() => runViewTransition(() => {
    navigate(catalogTo)
    window.scrollTo({ top: 0, left: 0, behavior: 'auto' })
  })}>返回首页</button></section>
  if (!product) return <section className="product-detail-state surface-panel"><div className="section-kicker">PRODUCT NOT FOUND</div><h1 className="page-title">商品暂时不可用</h1><p>这个商品可能已经下架，或者链接已经过期。</p><button className="button button-secondary" onClick={() => runViewTransition(() => navigate(spaceSlug ? `/spaces/${spaceSlug}#catalog` : '/#catalog'))}><ArrowLeft size={16} />返回商品目录</button></section>

  return <ProductDetailView product={product} backTo={spaceSlug ? `/spaces/${spaceSlug}#catalog` : '/#catalog'} redeemTo={spaceSlug ? `/spaces/${spaceSlug}#redeem` : '/#redeem'} />
}
