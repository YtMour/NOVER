import { useCallback, useEffect, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { RotateCcw, Search, X } from 'lucide-react'
import { ApiError, fetchProducts } from '../../lib/api'
import type { ProductSort, UpdatePolicy } from '../../types'
import { CatalogSkeleton } from '../../components/Skeleton'
import { EmptyState } from '../../components/EmptyState'
import { StatusMessage } from '../../components/StatusMessage'
import { ProductCard } from './ProductCard'
import './catalog.css'

/** 输入停顿这么久后才写入 ?q=，避免每敲一个字符都打一次接口。 */
const SEARCH_DEBOUNCE_MS = 300

/** 与后端 q 的上限保持一致：超过 60 字符的 ?q=（例如外链）在这里截断。 */
const QUERY_MAX_RUNES = 60

const SORT_OPTIONS: { value: ProductSort; label: string }[] = [
  { value: 'latest', label: '最近发布' },
  { value: 'name', label: '名称' },
]

const POLICY_OPTIONS: { value: '' | UpdatePolicy; label: string }[] = [
  { value: '', label: '全部' },
  { value: 'LIFETIME', label: '长期更新' },
  { value: 'TILL_DATE', label: '限时更新' },
  { value: 'CURRENT_ONLY', label: '仅当前版本' },
]

function normalizeSort(value: string | null): ProductSort {
  return value === 'name' ? 'name' : 'latest'
}

function normalizePolicy(value: string | null): '' | UpdatePolicy {
  return value === 'LIFETIME' || value === 'TILL_DATE' || value === 'CURRENT_ONLY' ? value : ''
}

/** 去掉首尾空白并按字符（不是字节/码元）截断，避免把非法长度的 q 送给后端。 */
function normalizeQueryValue(value: string | null) {
  return Array.from((value ?? '').trim()).slice(0, QUERY_MAX_RUNES).join('')
}

function errorText(error: unknown) {
  // 后端把 message 写在错误体里（400 invalid_product_filter 时也一样），
  // 前端只负责展示，不做二次改写。
  if (error instanceof ApiError) return error.message
  return '产品目录暂时无法加载，请稍后重试。'
}

/**
 * 公开目录列表（v0.7.0）：服务端搜索、排序与更新策略筛选。
 * URL 是筛选状态的唯一来源（?q= / ?sort= / ?update_policy=），刷新、分享和
 * 浏览器前进后退都能还原同一次浏览。
 */
export function CatalogSection({ spaceSlug }: { spaceSlug?: string }) {
  const [params, setParams] = useSearchParams()
  const urlQuery = normalizeQueryValue(params.get('q'))
  const sort = normalizeSort(params.get('sort'))
  const policy = normalizePolicy(params.get('update_policy'))
  const [search, setSearch] = useState(urlQuery)
  // 记录最近一次由本组件写入 URL 的值，用来区分「自己写的」和「后退/外链进来的」。
  const lastWrittenQuery = useRef(urlQuery)

  const updateFilters = useCallback(
    (next: { q?: string | null; sort?: ProductSort; updatePolicy?: '' | UpdatePolicy }) => {
      setParams((previous) => {
        const updated = new URLSearchParams(previous)
        if ('q' in next) {
          const trimmed = next.q?.trim() ?? ''
          if (trimmed) updated.set('q', trimmed)
          else updated.delete('q')
        }
        if ('sort' in next) {
          if (next.sort && next.sort !== 'latest') updated.set('sort', next.sort)
          else updated.delete('sort')
        }
        if ('updatePolicy' in next) {
          if (next.updatePolicy) updated.set('update_policy', next.updatePolicy)
          else updated.delete('update_policy')
        }
        return updated
      }, { replace: true })
    },
    [setParams],
  )

  // 输入防抖：停顿 300ms 后把搜索词写进 ?q=。
  useEffect(() => {
    const trimmed = search.trim()
    if (trimmed === urlQuery) return
    const timer = window.setTimeout(() => {
      lastWrittenQuery.current = trimmed
      updateFilters({ q: trimmed })
    }, SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [search, urlQuery, updateFilters])

  // 后退/前进或外链改了 ?q= 时，把输入框同步回去。
  useEffect(() => {
    if (urlQuery === lastWrittenQuery.current) return
    lastWrittenQuery.current = urlQuery
    setSearch(urlQuery)
  }, [urlQuery])

  const products = useQuery({
    // 筛选条件进入 queryKey，切换排序或策略会立刻重新取数。
    queryKey: ['public-products', spaceSlug ?? '', urlQuery, sort, policy],
    queryFn: () => fetchProducts({ space: spaceSlug, q: urlQuery, sort, updatePolicy: policy || undefined }),
    placeholderData: keepPreviousData,
    staleTime: 60_000,
  })

  const items = products.data?.items ?? []
  const hasFilters = Boolean(urlQuery) || sort !== 'latest' || policy !== ''

  function clearFilters() {
    lastWrittenQuery.current = ''
    setSearch('')
    setParams((previous) => {
      const updated = new URLSearchParams(previous)
      updated.delete('q')
      updated.delete('sort')
      updated.delete('update_policy')
      return updated
    }, { replace: true })
  }

  return (
    <div className="catalog-body">
      <div className="catalog-toolbar catalog-filterbar">
        <div className="catalog-search">
          <Search size={15} aria-hidden="true" />
          <input
            type="search"
            value={search}
            maxLength={60}
            enterKeyHint="search"
            onChange={(event) => setSearch(event.target.value)}
            placeholder="搜索产品名称或简介"
            aria-label="搜索产品名称或简介"
          />
          {search && (
            <button type="button" className="catalog-search-clear" onClick={() => { setSearch(''); updateFilters({ q: '' }) }}>
              <X size={13} aria-hidden="true" />清空
            </button>
          )}
        </div>
        <div className="catalog-filterbar-controls">
          <label className="catalog-sort">
            <span className="catalog-sort-label">排序</span>
            <select
              value={sort}
              aria-label="商品排序方式"
              onChange={(event) => updateFilters({ sort: event.target.value === 'name' ? 'name' : 'latest' })}
            >
              {SORT_OPTIONS.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
            </select>
          </label>
          <div className="catalog-policy" role="group" aria-label="按更新策略筛选">
            {POLICY_OPTIONS.map((option) => (
              <button
                key={option.value || 'all'}
                type="button"
                className={`catalog-policy-pill ${policy === option.value ? 'is-active' : ''}`}
                aria-pressed={policy === option.value}
                title={`更新策略：${option.value || 'ALL'}`}
                onClick={() => updateFilters({ updatePolicy: option.value })}
              >
                {option.label}
              </button>
            ))}
          </div>
          {hasFilters && (
            <button type="button" className="catalog-filter-reset" onClick={clearFilters}>
              <RotateCcw size={13} aria-hidden="true" />清空筛选
            </button>
          )}
        </div>
        <span className="catalog-result-count" role="status" aria-live="polite">
          {products.isLoading ? '正在检索…' : hasFilters ? `筛选命中 ${items.length} 个产品` : `共 ${items.length} 个产品`}
        </span>
      </div>

      {products.isError ? (
        <div className="catalog-error">
          <StatusMessage>{errorText(products.error)}</StatusMessage>
          <button type="button" className="button button-secondary" onClick={() => void products.refetch()} disabled={products.isFetching}>
            {products.isFetching ? '正在重新连接…' : '重新加载目录'}
          </button>
        </div>
      ) : products.isLoading ? (
        <CatalogSkeleton />
      ) : items.length ? (
        <div className="product-grid">
          {items.map((product, index) => <ProductCard key={product.id} product={product} index={index} spaceSlug={spaceSlug} />)}
        </div>
      ) : hasFilters ? (
        <EmptyState
          title="没有找到匹配的产品"
          description="换个关键词，或清空筛选看看全部产品。"
          action={<button type="button" className="button button-secondary" onClick={clearFilters}>清空筛选</button>}
        />
      ) : (
        <EmptyState title="目录暂时为空" description="当前没有公开商品，稍后再来看看。" />
      )}
    </div>
  )
}
