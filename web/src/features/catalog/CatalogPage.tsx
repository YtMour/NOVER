import { useParams } from 'react-router-dom'
import { CatalogSection } from './CatalogSection'

/**
 * 独立目录页：自带标题与目录列表。
 * 路由由 Lead 在 App.tsx 里决定挂在 / 还是 /catalog；也支持直接使用
 * <CatalogSection spaceSlug={spaceSlug} /> 替换现有页面里的目录区块。
 */
export function CatalogPage() {
  const { spaceSlug } = useParams()
  return (
    <div className="home-page">
      <section id="catalog" className="catalog-section">
        <div className="section-heading-row">
          <div>
            <div className="eyebrow"><span className="eyebrow-line" /> SELECTED COLLECTION</div>
            <h2>正在交付的产品</h2>
          </div>
          <span className="section-side-note">按关键词、排序与更新策略浏览公开目录</span>
        </div>
        <CatalogSection spaceSlug={spaceSlug} />
      </section>
    </div>
  )
}
