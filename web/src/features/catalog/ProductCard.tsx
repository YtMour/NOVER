import { Link } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowUpRight } from 'lucide-react'
import { getProductVisual } from '../../lib/productVisuals'
import { prefetchProductDetail } from '../../lib/preload'
import type { Product } from '../../types'

/** 公开目录卡片：沿用 v0.4.0 的卡片结构与视觉 token，只换了数据来源。 */
export function ProductCard({ product, index, spaceSlug }: { product: Product; index: number; spaceSlug?: string }) {
  const queryClient = useQueryClient()
  const cover = product.images?.[0]
  const fallback = getProductVisual(product.id, index)
  function warmDetail() {
    void prefetchProductDetail(queryClient, product.id, spaceSlug)
    const coverUrl = product.images?.[0]?.url
    if (coverUrl) {
      const image = new Image()
      image.decoding = 'async'
      image.src = coverUrl
    }
  }
  return (
    <Link
      to={spaceSlug ? `/spaces/${spaceSlug}/products/${product.id}` : `/products/${product.id}`}
      className={`product-card product-card--${index % 3}`}
      onPointerEnter={warmDetail}
      onFocus={warmDetail}
      onTouchStart={warmDetail}
    >
      <div className="product-card-cover"><img src={cover?.url ?? fallback.src} alt={cover?.alt_text || fallback.alt} loading={index === 0 ? 'eager' : 'lazy'} /><span>数字产品</span></div>
      <div className="product-card-copy"><div className="product-card-top"><span className="product-index">0{index + 1}</span><ArrowUpRight size={16} aria-hidden="true" /></div><h3>{product.name}</h3><p>{product.description || '数字产品交付资源。'}</p><div className="product-card-foot"><span>查看商品详情</span><span>NOVER / {product.id.slice(0, 6).toUpperCase()}</span></div></div>
    </Link>
  )
}
