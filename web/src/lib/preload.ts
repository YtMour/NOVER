import type { QueryClient } from '@tanstack/react-query'
import { loadProductDetail } from './api'
import { lazyWithPreload } from './lazyWithPreload'

const productDetail = lazyWithPreload(() => import('../features/redeem/ProductDetailPage').then((module) => ({ default: module.ProductDetailPage })))
const joinPage = lazyWithPreload(() => import('../features/join/JoinPage').then((module) => ({ default: module.JoinPage })))
// 交付页带着 anime.js（约 40KB）和下载记录面板；首屏用不到，拆出去让首页更轻。
const deliveryPage = lazyWithPreload(() => import('../features/delivery/DeliveryPage').then((module) => ({ default: module.DeliveryPage })))

export const ProductDetailPage = productDetail.Component
export const JoinPage = joinPage.Component
export const DeliveryPage = deliveryPage.Component
export const preloadDeliveryPage = deliveryPage.preload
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
