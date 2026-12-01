import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { ArrowDown, ArrowRight, Download, KeyRound, ShieldCheck, ShoppingBag } from 'lucide-react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { ApiError, loadPublicProducts, redeemCode } from '../../lib/api'
import { runViewTransition } from '../../lib/viewTransition'
import { StatusMessage } from '../../components/StatusMessage'
import { useToast } from '../../components/Toast'
import { CatalogSection } from '../catalog/CatalogSection'

/**
 * 兑换链接（?code=NVR-…）带来的预填值：只做大写与去空白，保留买家拿到的分隔符；
 * 真正的格式校验交给 redeemCode，避免这里把链接里的字符改写掉。
 */
function normalizeIncomingCode(value: string | null) {
  return (value ?? '').replace(/\s+/g, '').toUpperCase()
}

export function RedeemPage() {
  const [searchParams] = useSearchParams()
  const incomingCode = normalizeIncomingCode(searchParams.get('code'))
  const [code, setCode] = useState(incomingCode)
  const inputRef = useRef<HTMLInputElement>(null)
  const navigate = useNavigate()
  const { notify } = useToast()
  const { spaceSlug } = useParams()
  const products = useQuery({ queryKey: ['public-products', spaceSlug], queryFn: () => loadPublicProducts(spaceSlug) })
  const productCount = products.data ? String(products.data.items.length).padStart(2, '0') : '—'
  const mutation = useMutation({
    mutationFn: redeemCode,
    onSuccess: ({ access_token, product_id }) => {
      sessionStorage.setItem('nover.deliveryToken', access_token)
      notify({ kind: 'success', message: '兑换成功，正在打开你的交付空间。' })
      runViewTransition(() => {
        // 交付页只在这次跳转内展示一次性成功横幅，所以把兑换结果放进路由 state。
        navigate('/delivery', { state: { redeemed: true, product_id } })
        window.scrollTo({ top: 0, left: 0, behavior: 'auto' })
      })
    },
    onError: (error: Error) => {
      // 网络异常是瞬时状态：走 toast（role=alert），表单内不再重复同一条 StatusMessage。
      if (error instanceof ApiError && error.code === 'network_error') {
        notify({ kind: 'error', title: '网络连接异常', message: error.message })
      }
    },
  })

  // 兑换链接带 code 时把输入框填好并聚焦；不自动提交，交给买家自己确认。
  useEffect(() => {
    if (!incomingCode) return
    const input = inputRef.current
    if (!input) return
    input.focus({ preventScroll: true })
    input.setSelectionRange(input.value.length, input.value.length)
  }, [incomingCode])

  // 兑换区块在长落地页靠下，商品目录异步渲染会改变它上面的高度；
  // 因此在买家自己滚动之前补几次对齐，让链接一进来就停在兑换框。
  useEffect(() => {
    if (!incomingCode) return
    let stopped = false
    const align = () => {
      if (stopped) return
      document.getElementById('redeem')?.scrollIntoView({ block: 'start' })
    }
    const stop = () => { stopped = true }
    window.addEventListener('wheel', stop, { passive: true, once: true })
    window.addEventListener('touchmove', stop, { passive: true, once: true })
    window.addEventListener('keydown', stop, { once: true })
    const timers = [0, 300, 900].map((delay) => window.setTimeout(align, delay))
    return () => {
      stopped = true
      timers.forEach((id) => window.clearTimeout(id))
      window.removeEventListener('wheel', stop)
      window.removeEventListener('touchmove', stop)
      window.removeEventListener('keydown', stop)
    }
  }, [incomingCode])

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    mutation.mutate(code)
  }

  return (
    <div className="home-page">
      <section className="home-hero">
        <div className="home-hero-copy">
          <div className="eyebrow"><span className="eyebrow-line" /> NOVER DIGITAL SPACE</div>
          <h1>探索数字，<br /><span>发现更多可能。</span></h1>
          <p className="home-lead">{spaceSlug && products.data?.space_name ? `${products.data.space_name} 的数字产品空间。` : '知屿是一个安静、可靠的数字产品空间。'}我们把独立软件、源码与创意资源整理成清晰的交付体验。</p>
          <div className="hero-actions">
            <a className="button button-primary" href="#catalog">浏览产品 <ArrowDown size={16} aria-hidden="true" /></a>
            <a className="text-action" href="#redeem">已有兑换码 <ArrowRight size={15} aria-hidden="true" /></a>
          </div>
          <div className="hero-assurance"><ShieldCheck size={17} /><span>一次购买，获得清晰、可追踪的数字交付。</span></div>
        </div>
        <div className="hero-product-strip" aria-label="NOVER 服务摘要"><span><strong>{productCount}</strong> 精选产品</span><span><strong>1:1</strong> 商品凭证</span><span><strong>24/7</strong> 自助领取</span></div>
      </section>

      <section id="catalog" className="catalog-section">
        <div className="section-heading-row">
          <div><div className="eyebrow"><span className="eyebrow-line" /> SELECTED COLLECTION</div><h2>正在交付的产品</h2></div>
          <span className="section-side-note">{productCount} PRODUCTS · 精选数字工具与创作资源</span>
        </div>
        <CatalogSection spaceSlug={spaceSlug} />
      </section>

      <section className="delivery-flow" aria-labelledby="delivery-flow-title">
        <div className="section-heading-row delivery-flow-heading">
          <div><div className="eyebrow"><span className="eyebrow-line" /> SIMPLE DELIVERY</div><h2 id="delivery-flow-title">从购买到领取</h2></div>
          <span className="section-side-note">三步进入你的专属交付空间</span>
        </div>
        <div className="flow-grid">
          <FlowStep index="01" icon={<ShoppingBag size={17} />} title="完成购买" copy="在你熟悉的平台选择需要的数字产品。" />
          <FlowStep index="02" icon={<KeyRound size={17} />} title="获得兑换码" copy="卖家发送一次性兑换码或取件凭证。" />
          <FlowStep index="03" icon={<Download size={17} />} title="进入交付空间" copy="输入兑换码，按需获取文件与后续更新。" />
        </div>
      </section>

      <section id="redeem" className="redeem-layout home-redeem-layout">
        <div className="redeem-copy">
          <div className="eyebrow"><span className="eyebrow-line" /> DIGITAL DELIVERY</div>
          <h2 className="redeem-title">领取你的<br /><span>数字内容。</span></h2>
          <p className="lead-copy">输入购买后获得的兑换码，前往专属交付空间。</p>
          <div className="quiet-note"><ShieldCheck size={18} strokeWidth={1.7} /><span>兑换后可在有效期内重新获取文件与更新。</span></div>
        </div>
        <div className="redeem-tool surface-panel">
          <div className="panel-heading"><div className="tool-icon"><KeyRound size={19} /></div><div><span className="section-kicker">ACCESS KEY</span><h2>输入兑换码</h2></div></div>
          <form onSubmit={submit} className="redeem-form">
            <label htmlFor="redeem-code">兑换码</label>
            <div className="input-wrap"><input ref={inputRef} id="redeem-code" name="code" value={code} onChange={(event) => setCode(event.target.value.toUpperCase())} placeholder="NVR-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XX" autoCapitalize="characters" autoComplete="off" spellCheck={false} required /></div>
            <div className="input-hint">兑换码包含 26 个字符，请留意字母与数字。</div>
            {mutation.isError && !(mutation.error instanceof ApiError && mutation.error.code === 'network_error') && <StatusMessage>{mutation.error.message}</StatusMessage>}
            <button className="button button-primary redeem-submit" type="submit" disabled={mutation.isPending}><span>{mutation.isPending ? '正在核验' : '继续领取'}</span><ArrowRight size={17} /></button>
          </form>
          <div className="panel-footnote"><span className="tiny-status-dot" /><span>你的文件由独立交付空间安全托管</span></div>
        </div>
      </section>
    </div>
  )
}

function FlowStep({ index, icon, title, copy }: { index: string; icon: ReactNode; title: string; copy: string }) {
  return <article className="flow-step"><div className="flow-step-top"><span className="product-index">{index}</span><span className="flow-step-icon">{icon}</span></div><h3>{title}</h3><p>{copy}</p></article>
}
