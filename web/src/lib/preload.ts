import type { QueryClient } from '@tanstack/react-query'
import { loadProductDetail } from './api'
import { lazyWithPreload } from './lazyWithPreload'

const productDetail = lazyWithPreload(() => import('../features/redeem/ProductDetailPage').then((module) => ({ default: module.ProductDetailPage })))
const joinPage = lazyWithPreload(() => import('../features/join/JoinPage').then((module) => ({ default: module.JoinPage })))

export const ProductDetailPage = productDetail.Component
export const JoinPage = joinPage.Component
export const preloadProductDetailPage = productDetail.preload
export const preloadJoinPage = joinPage.preload

export function prefetchProductDetail(queryClient: QueryClient, productID: string, spaceSlug?: string) {
  preloadProductDetailPage()
  return queryClient.prefetchQuery({
    queryKey: ['product-detail', spaceSlug ?? null, productID],
    queryFn: () => loadProductDetail(productID, spaceSlug),
    staleTime: 60_000,
  })
}
