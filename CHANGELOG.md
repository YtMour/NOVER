# Changelog

本文件记录 NOVER 对外可见的版本变化。版本号与 git tag（建议 `v0.2.0`）对齐。

## [0.10.17] - 2026-12-09

主题：传输与缓存性能。

### 优化

- **预压缩 + gzip_static**：构建期 `gzip -9` 生成 `.gz`，nginx 命中直接发送，首屏 JS/CSS 从 554 KB 降到 176 KB（3.2×），且不再逐请求压缩。
- **强缓存**：`/assets/*` 带内容哈希 → `immutable, max-age=1y`；`index.html` 保持 `no-cache`；商品效果图按 ID 不可变 → 长缓存（并用 `proxy_hide_header` 覆盖上游 `no-store`）。
- **分包**：Vite `manualChunks` 拆出 react / react-router / tanstack-query；交付页（anime.js）与商品详情（markdown）改为路由级懒加载。首屏从单个 541 KB 大包变成 5 个可并行的小包。
- **上游长连接**：nginx `upstream keepalive`，消除每请求新建 TCP 的开销。
- **API 微缓存**：公开只读路径（商品目录/详情、SEO、sitemap/robots）30–300 秒；带 `Authorization` 的请求不进缓存。
- **封面图**：演示商品封面从 681 KB PNG 换成 88 KB JPEG（7.8×），`og:image` 同步变小。
- 新增 `scripts/qa/perf-smoke.mjs` 与 `npm run qa:perf`，可复现地测量传输字节、API p50/p95、RPS、冷/回访页面指标；结论写入 [docs/performance.md](docs/performance.md)。

### 实测（同一台机器）

| 指标 | 前 | 后 | 倍数 |
| --- | --- | --- | --- |
| 首屏 JS+CSS（gzip） | 554 KB | 176 KB | 3.2× |
| 回访传输 | 260 KB | ≈0.3 KB | ≈870× |
| 回访 load | 127 ms | 19 ms | 6.7× |
| 封面图 | 681 KB | 88 KB | 7.8× |
| 目录 API 吞吐 | 3.6–5.0k RPS | 6.4–10.7k RPS | 1.8–2.9× |

冷启动上限由 react-dom（gzip 69 KB）决定，3.2× 是当前工程手段的合理值；10× 在回访与图片上成立。

## [0.10.16] - 2026-12-09

主题：SEO 与可分享性。

### 新增（服务端）

- `GET /sitemap.xml`：首页、默认租户商品页、各 ACTIVE 空间与其商品页，单文件 50000 条上限，`application/xml`。
- `GET /robots.txt`：公开页 Allow，`/ops-*`、`/api/`、`/metrics` 等Disallow，指向 sitemap。
- `GET /seo/product/{id}`、`GET /seo/spaces/{slug}/product/{id}`、`GET /seo/site`：JSON 输出 `title`（≤60 字符）、`description`（≤155 字符，按字符截断）、`canonical`、`og_image`、`json_ld`（schema.org Product + BreadcrumbList，不含价格）。仅 ACTIVE 商品，否则 404。
- 绝对地址推导：`PUBLIC_BASE_URL` → `STOREFRONT_URL` → 请求 Host；默认 Compose 已注入 `PUBLIC_BASE_URL=http://localhost:45173`，避免 sitemap 把爬虫引到 API 端口。

### 新增（买家端）

- `web/src/lib/seo.ts`：幂等写入 title / meta description / OG / twitter / canonical / JSON-LD（单个 `data-nover-seo` 节点，可清除）。
- 商品详情：`{商品名} · 知屿 NOVER`、简介截断 155、canonical 为当前 pathname、og:image 用首图绝对地址、JSON-LD Product + BreadcrumbList；404/加载态不残留上一条商品元数据。
- 首页与加入页有独立元数据；离开详情页时重置站点默认并清 JSON-LD。
- `web/nginx.conf`：`/sitemap.xml`、`/robots.txt`、`/seo/*` 代理到 API 并带 `X-Forwarded-*`，爬虫从买家端域名即可取到。

### 修复

- `productImageJSON`：非默认租户的商品图 URL 重写为 `/api/v1/spaces/{slug}/products/{id}/images/...`，修复商户空间详情页图片 404。

## [0.10.15] - 2026-12-08

主题：统一确认弹层与视觉冒烟。

### 新增

- **统一确认弹层**：`ConfirmProvider` + `useConfirm()` 替换控制台全部 12 处 `window.confirm`（删除端点/效果图/草稿文件、撤销兑换码与邀请、归档商品、轮换密钥、撤销会话、强制 MFA、批量重放）。弹层带标题、影响说明、要点列表与「取消 / 确认」，危险操作默认聚焦「取消」，支持 `Esc` 与遮罩关闭并把焦点还给触发按钮；移动端为底部抽屉。
- **视觉冒烟 `scripts/qa/visual-smoke.mjs`**：playwright-core + 本机 Chrome，覆盖买家端 3 个页面与后台 11 个视图 × 3 个宽度 × 明暗两套主题，共 84 个组合。断言：无浏览器默认按钮、无横向溢出、无 `undefined/NaN/Invalid Date` 文案、无 console 异常、控件视觉高度 ≥28px。`--screenshots` 输出截图与 `report.json`。
- npm 脚本 `qa:visual` / `qa:visual:shots`；CI 新增 `visual` job（安装 Chrome → 起服务栈 → 取运营令牌 → 跑冒烟）。

### 修复（冒烟首跑发现）

- `.text-icon-button` 只有文字行高 15px、`.ops-health` 告警 chip 26px：补到 28px（窄屏 32px），并用伪元素把命中区扩到 40px。
- 部署设置页在 390px 下横向溢出 2px：收紧存储路径与用量条的换行。

## [0.10.14] - 2026-12-08

主题：买家找回入口与商品图片排序。

### 新增

- **兑换码找回 / 状态查询**：`POST /api/v1/redeem/lookup`，公开接口、按 IP 限流。返回 `ASSIGNED` / `ACTIVE` / `SUSPENDED` / `REVOKED` / `REFUNDED` / `EXPIRED` 六态；只有 `ACTIVE` 重新签发交付门票并轮换 `access_token_hash`（旧链接立即失效），其余状态绝不返回 token。
- 用户端兑换表单下新增「忘记链接？查询兑换码状态」：展开后输入码查询，展示状态卡片；生效中可直接进入交付空间，失效态给出原因与联系卖家提示。
- **商品图片排序**：迁移 `0016` 增加 `product_images.sort_order` 并按创建顺序回填；列表、公开详情与目录统一按 `sort_order, created_at, id` 排序。
- `PUT /products/{id}/images/order`（必须是该商品全部图片的精确排列，否则 `400 invalid_image_order`）与 `PATCH /products/{id}/images/{imageID}`（`alt_text` ≤240 字符），均写审计。
- 控制台图片管理新增上移/下移与内联说明编辑，保存后立即刷新；列表返回 `sort_order` 便于核对。

### 修复

- 重复兑换已兑换码时改为**轮换**门票（新 token + 更新哈希），与找回接口语义一致，泄露的旧链接不再长期有效。

## [0.10.13] - 2026-12-08

主题：告警闭环、批量兑换码与 README 重构。

### 新增

- `GET /ops/health` 追加 `storage_used_bytes`、`storage_soft_limit_bytes`、`storage_usage_ratio`、`storage_over_soft_limit`、`storage_error`；存储聚合失败只降级该块，不影响投递/导出/工单计数。
- 控制台健康条新增存储超软配额警示（点击进入部署设置）；用量暂不可读时只做中性提示，不抢警示位。
- `deploy/prometheus/nover.rules.yml`：9 条开箱可用告警规则（API 不可用/未抓取、5xx 比例、运营指标失明、Webhook 死信、审计导出失败、存储超软配额、存储比例过高），阈值与处置见 [docs/alerting.md](docs/alerting.md)。
- `POST /codes/bulk-action`：1–100 条兑换码批量暂停/恢复/撤销/退款，返回 `updated` 与逐条 `skipped`（含状态与原因），只影响本租户并写审计。
- 控制台兑换与下载记录支持多选、全选当前列表、批量操作条，以及「成功 N / 跳过 M」汇总与可展开的跳过原因。

### 文档

- **README 重写为“介绍页”**：面向第一次打开仓库的人，讲清它是什么、给谁用、长什么样、三步怎么开始；技术细节交给 `docs/`，不再把接口表、环境变量和不变量堆在首页。配图（品牌横幅、流程图、买家/后台真实截图）位于 `docs/assets/`。

## [0.10.12] - 2026-12-04

主题：本地存储可观测（不做 S3，无需外部依赖）。

### 新增

- `STORAGE_SOFT_LIMIT_BYTES` 环境变量（默认 0 = 不设限，负数/非法值启动失败）：**只观测、只告警，永不阻断上传**。
- `/system/status` 的 `storage` 扩展为 `used_bytes`、`asset_bytes`、`attachment_bytes`、`soft_limit_bytes`、`usage_ratio`、`over_soft_limit`；用量来自交付文件与工单附件两张表，跨租户聚合，审计导出产物不计入（临时文件，由 maintenance 清理）。聚合失败时字节归零并附 `storage_error`，不影响其余状态。
- `/metrics` 追加 `nover_storage_used_bytes`、`nover_storage_asset_bytes`、`nover_storage_attachment_bytes`、`nover_storage_soft_limit_bytes`、`nover_storage_usage_ratio`、`nover_storage_over_soft_limit`，与既有运营 gauge 共用 2s 超时与降级。
- 控制台「部署设置 → 系统状态」显示已用大小、软配额百分比与用量条；超限时整卡转警示色并说明不会阻断上传；未设配额时显示「未设软配额」且不画条。

### 新增（运营与买家）

- 运营分析面板支持 7/30/90 天切换（`keepPreviousData`，切换不闪空），并可导出当前窗口 CSV（UTF-8 BOM，含 totals 与 Top 商品）。
- 买家交付页新增合并提醒：权益 7 天内到期、剩余下载 ≤2 次时显示一条 `role="status"` 提示；已过期/额度耗尽的既有状态不重复。
- 买家「下载记录」增加全部/成功/失败筛选（对齐 `STARTED`/`FAILED`），保留刷新、复制追踪码与分页，空态区分“没有记录”与“当前筛选无结果”。

## [0.10.11] - 2026-12-01

主题：生产可观测性与运营分析。

### 新增

- `/metrics` 追加运营 gauge：`nover_webhook_deliveries{status}`、`nover_audit_exports{status}`、`nover_entitlements_active`、`nover_redeem_codes_available`，跨租户聚合、无 tenant 标签；DB 查询 2s 超时，失败时输出 `nover_operational_metrics_ok 0` 且不打断 HTTP 指标。
- 控制台新增 `GET /analytics?days=7|30|90`（`activity.read`）：窗口内兑换/下载/退款/活跃权益、每日趋势、Top 5 商品、7 天内到期可兑换码；租户只来自会话。
- 「数据总览」新增近 30 天运营分析面板：4 个 KPI、纯 CSS 双色日柱状图、Top 商品比例条，失败时整块隐藏。
- 用户端 `index.html` 增加首屏静态启动骨架（顶栏/hero/目录/兑换卡），深色与减少动效分支齐全，React 挂载后移除，覆盖 HTML→JS 之间空白。

### 验证

- `/metrics` 输出合法 Prometheus 文本，demo 数据 `nover_webhook_deliveries{status="DEAD"} 3`、`nover_audit_exports{status="DONE"} 14`、活跃权益 3、可兑换码 1。
- `/analytics?days=30` 返回 30 天补零序列、Top 商品与 KPI；`days=14` 返回 `400 invalid_window_days`。
- 启动骨架 1440/390 无横向溢出，挂载后 `#boot-skeleton` 消失。

## [0.10.10] - 2026-12-01

主题：买家兑换闭环、商户发布向导与 Webhook 运维。

### 新增

- **兑换链接预填**：用户端读取 `?code=NVR-...`，自动大写、去空白后填入兑换框并聚焦，滚动到兑换区块；不自动提交，仍需买家确认。
- **一次性兑换成功横幅**：兑换成功跳转交付页时通过路由 state 传递结果，交付页显示可关闭的成功提示；刷新或返回不会重复出现。
- 控制台商品页新增 **5 步发布向导**：商品资料、效果图、版本、交付文件、发布，显示进度与真实状态；每步可跳到对应区块，保留原发布门槛。
- Webhook 新增 **24h 投递统计**：`GET /webhooks/stats` 返回每端点 total/delivered/failed/dead/pending 与 success_rate；控制台顶部展示概览。
- Webhook 新增 **批量重放**：`POST /webhooks/deliveries/replay-bulk` 只重放 `FAILED`/`DEAD`，支持端点过滤、写审计；控制台提供「重放全部失败」并二次确认。

### 修复

- 下载成功后刷新交付页「下载记录」查询，追踪码立即出现（复用已有 `DeliveryTracePanel`）。
- 已持有交付 token 的买家打开带 `?code=` 的新兑换链接时，不再被自动跳回旧交付页，仍可兑换新码。

## [0.10.9] - 2026-12-01

主题：控制台视图级懒加载。

### 新增

- 控制台把 Webhooks、审计、成员、工单、下载追踪、账户安全六个视图拆成独立 chunk，`AdminPage` 从 339KB 降到 267KB（gzip 82.8KB），六个视图 chunk 为 5.6–17.3KB。
- 左侧导航在鼠标悬停、键盘聚焦、触摸开始时预取对应视图模块；预热后点击直接渲染，不再经过 Suspense 骨架。
- 视图懒加载统一 `Suspense` 边界，fallback 使用 `AdminViewSkeleton`（`SkeletonRows`），放在运营网格第 2 列，深链首次打开时不再闪空白。
- 控制台复用 `lazyWithPreload`：模块就绪后同步渲染，避免 React.lazy 的二次 Suspense。

### 验证

- 预热前 Webhooks chunk 资源 0 条；pointerover 后 1 条；点击后 hash 切到 `#webhooks`，骨架不出现。
- 深链 `#members` 首次打开：`AdminViewSkeleton` 位于内容列（x=256，宽 1160），无横向溢出，加载后正常显示。
- 控制台视图切换仍走 View Transition（`nover-console` 快照），类名检查 317/372 通过。

## [0.10.8] - 2026-12-01

### 修复

- **打开商品后保留首页滚动位置**：新增滚动管理，普通前进导航在 View Transition 提交时同步回到顶部；浏览器后退/前进按 `location.key` 恢复离开时的位置。
- 带 `#catalog` / `#redeem` 的跨页链接在目标页渲染后滚动到对应区块，不再被顶部重置打断；兑换成功跳交付页、错误页返回首页也同步置顶。
- 滚动位置按 history key 记录，不在路由切换时把旧页位置误写到新 key；返回首页能恢复到离开时的 1200px 附近（实测）。

## [0.10.7] - 2026-12-01

主题：用预取和骨架把“等待”藏起来。

### 新增

- **商品卡预热**：鼠标悬停、键盘聚焦或触摸开始时，并行预取商品详情路由 chunk、详情 API 与封面图；命中后点击卡片不再出现骨架屏。
- **可预加载的 lazy 组件**：用户端路由改为 `lazyWithPreload`，模块加载完成后同步渲染，避免“已经 import 过但 React.lazy 还要在 Suspense 里等一帧”的二次骨架。
- 商品详情路由使用独立 `ProductDetailSkeleton` 作为 Suspense fallback，冷启动时骨架结构对齐真实页面，减少布局跳动。
- 商品详情查询 `staleTime: 60s`；公开目录使用 `keepPreviousData` 和 60s staleTime，筛选/排序时保留旧列表而不是闪回骨架。

### 优化

- 冷加载时骨架切换为内容增加 320ms 淡入上移；若内容是在 View Transition 中挂载，则跳过该动画，由视图过渡负责显隐，避免双重淡入。
- Markdown 正文图片增加 `loading="lazy"` 与 `decoding="async"`。
- 商品详情封面图在卡片预热阶段解码，减少进入详情页后的图片跳变。

## [0.10.6] - 2026-12-01

主题：真正的页面切换过渡。

### 新增

- **用户端 SPA 页面切换使用 View Transition API**：内部链接点击在路由更新前启动视图过渡，只对主内容命名（`nover-main`），顶栏与页脚保持稳定；旧页面 240ms 上移淡出并轻微模糊，新页面 360ms 上移淡入。
- **控制台视图切换使用 View Transition API**：`navigateView` 在 `flushSync` 中更新视图并启动过渡（`nover-console`），不再先瞬间替换再淡入子元素。
- 全局链接拦截只处理同源、普通左键、非下载、非 `/api/` 的内部链接；外链、下载、`target=_blank`、修饰键点击保持浏览器原生行为。兑换成功、错误页返回等程序化导航同样包进视图过渡。
- 不支持 View Transition API 或 `prefers-reduced-motion: reduce` 时自动回退：用户端继续使用 GSAP 进场，控制台继续使用内容区 320ms 错峰淡入；主题颜色过渡与菜单动效保持原有降级。

## [0.10.5] - 2026-12-01

### 修复

- **商品详情返回入口紧贴顶栏**：新增 `.product-detail-nav` 容器，桌面在顶栏下留 28px、移动端留 20px，再放 44px 高的返回按钮；不再与页面顶边齐平。
- **顶栏大空隙**：`.join-link` 与 `.theme-control` 同时设置 `margin-left:auto`，把可用空间从中间劈开，导致「加入我们」与主题按钮之间出现约 510px 空白；现在主题按钮固定跟随「加入我们」10px，控制台同样紧邻 API 版本。
- **顶栏触控目标过小**：品牌入口 34px、加入我们 36px、主题按钮 38px；分别补到 44px 高，主题按钮用伪元素把命中区扩到 44px 而不改变视觉尺寸。
- **搜索与排序实际点击区只有 20px**：输入框/下拉框在 42px 外框里只有文字行高度；现在撑满 40px，点击框内任意位置都能聚焦。
- 加入页「已有运营账号」说明从 9px 提升到 10px。

## [0.10.4] - 2026-12-01

### 修复

- **商品详情「返回商品目录」过小**：原来是无边框的 11px 纯文字链接、图标 15px、没有触控高度，深色主题下也不明显。改为 44px 高的边框按钮式链接，13px/560 字重、13–15px 内边距、7px 圆角与浅阴影，深浅色主题分别使用 token。
- 增加悬停底色、浮起 1px 与箭头左移反馈，按下缩放；键盘焦点保留 2px outline。编辑预览里的同名入口保持不可点击外观，避免误触。

## [0.10.3] - 2026-12-01

主题：外观三态与全站动效收敛。

### 新增

- **跟随系统 / 浅色 / 深色三态外观**：默认跟随操作系统 `prefers-color-scheme`，系统切换时页面实时响应；顶部外观按钮改为菜单，手动选择浅色或深色后不再被系统覆盖，偏好保存在 `nover.theme` / `nover.console.theme`。
- 外观菜单支持点击外部关闭、`Esc` 关闭并归还焦点，当前模式用勾选与 `aria-checked` 标识；浅色/深色/自动分别使用太阳/月亮/显示器图标。
- 主题切换时对背景、文字、边框、阴影、描边做 380ms 颜色过渡；图标切换带轻微旋转缩放，菜单展开带位移淡入。

### 优化

- **路由动效重新触发**：用户端 `.page-motion` 之前只在首次挂载时执行 GSAP 进场，现在按 `pathname` 重新执行 380ms 淡入上移，前进/后退同样生效。
- **控制台视图切换**：切换运营视图时对内容区执行 320ms 错峰淡入上移，标题、导航与健康条保持稳定，不打断操作。
- 命令面板遮罩/对话框、Toast、主题菜单统一缓动；按钮、图标按钮、导航与视图标签统一 `ease-standard`，减少各处 150/250/320ms 混用造成的节奏断裂。
- `prefers-reduced-motion: reduce` 下所有新增动画与主题颜色过渡均关闭，信息与状态完整。

## [0.10.2] - 2026-12-01

主题：Webhook 控制台重做与界面质量门。

### 修复

- **Webhook 页大量按钮无样式**：`ghost-button`、`primary-button` 在控制台样式表中从未定义，创建、刷新、测试、轮换、删除等按钮全部落回浏览器默认样式；统一改为设计系统的 `button button-secondary` / `button button-primary`。
- **Webhook 表单与表格风格割裂**：旧的 `--border-subtle` 兜底、12px 圆角和 13px 字号与运营控制台不一致；统一为 `--line` / `--surface-muted` / 6px 圆角 / 11–12px 字号，并补齐深色主题。
- **支持页与申请页缺失类**：`.asset-meta`、`.meta-separator`、`.applicant-status-view` 无样式，导致工单元信息挤在一起、待审核页宽度失控；补上布局规则。
- **删除端点后投递过滤残留**：删除当前过滤中的端点会留下「已删除」chip；现在删除时自动清除过滤。

### 新增

- **投递详情抽屉**：点击投递行的眼睛按钮查看状态、尝试次数、下次重试、HTTP 响应、错误原因与完整 Payload，可复制 JSON、直接重新排队；桌面右侧滑入，移动端底部抽屉，Esc 关闭。
- **Webhook 表单体验**：客户端校验 HTTPS 与 URL 格式；点击编辑自动滚动到表单；表格操作改为带 `title`/`aria-label` 的紧凑图标按钮。
- **类名检查进入构建**：`console/scripts/check-classes.mjs` 扫描 TSX 中静态类名与 `styles.css`，缺失类或未定义基础按钮类直接让 `npm run build` 失败。
- 演示数据：本地租户新增「Aurora 像素字体包」商品、1.0.0 发布、封面图、交付文件与两枚兑换码（一枚已兑换并下载），用于走查真实发布/兑换链路；未写入 Git。

## [0.10.1] - 2026-12-01

主题：控制台样式回归修复与兑换码联动。

### 修复

- **命令面板弹层尺寸异常**：弹层原先渲染在 `.operator-session` 内，被 `.operator-session > div` 的 `display:grid` 覆盖，宽度塌缩为约 306px、遮罩错位；改为 `createPortal` 挂载到 `body`，桌面恢复 640px 居中弹层。
- **审计过滤栏错位**：上一版新增 `resource_id` 输入后仍按三列网格布局，操作按钮掉到第二行；桌面改为四列（三输入 + 操作），1050px 以下 2×2，760px 以下单列。
- **取消导出状态文案**：被取消的导出任务显示「已取消／操作者已取消」，不再显示「失败」和内部错误串。

### 新增

- 命令面板接入兑换码：可按商品名、兑换码后缀、`code_id`、外部订单号搜索，跳转 `#codes?focus=<code_id>`。
- 兑换与下载记录支持深链过滤，显示「仅看兑换码」筛选条与清除按钮；超出最近记录范围时给出明确空态。
- 命令面板关闭（Esc、遮罩、关闭键、选中结果）后焦点归还触发按钮，触发按钮补 `aria-haspopup` 与 `aria-expanded`。

## [0.10.0] - 2026-12-01

主题：控制台「找得到、连得上、看得懂」——全局命令面板、跨模块深链、运营健康聚合与更安全的删除/取消语义。

### 控制台体验

- **全局命令面板（⌘/Ctrl+K）**：任意页面可搜索商品、售后工单、Webhook 端点与页面，↑↓/Enter/Esc 全键盘操作，带 `role=dialog`、`aria-activedescendant` 与移动端降级。
- **跨模块深链**：控制台 hash 路由扩展为 `#<view>?focus=<id>`；商品、工单、Webhook 端点结果直接定位到对应详情/过滤视图，刷新和浏览器前进后退保留焦点。
- **运营健康条**：顶部汇总失败/死信投递、失败导出、逾期工单与未首次响应工单，一键跳转到对应已过滤页面；状态正常时显示绿色提示。
- **导出历史取消**：`PENDING` 任务可在审计页直接取消，失败原因显示 `cancelled by operator`。
- **Webhook 软删除文案**：删除确认说明端点立即失效、排队投递取消、历史投递保留。
- **审计筛选**：新增 `resource_id` 输入（深链自动填入），配合 `resource_type` 精确定位单个资源。

### API 与数据

- 新增 `GET /ops/health`（`activity.read`）：单次聚合当前租户的投递/导出/工单计数，全部由服务端会话租户决定。
- 新增 `DELETE /audit-exports/{id}`（`audit.read`）：仅取消 `PENDING`；`RUNNING`/已结束返回 `409 export_not_cancellable`，不存在 `404 export_not_found`。
- 审计列表新增 `resource_id` 精确过滤（最长 128，超长 `400 invalid_audit_filter`），迁移 `0015_audit_resource_index.sql` 增加租户内资源索引。
- 迁移 `0014_webhook_soft_delete.sql`：`webhook_endpoints.deleted_at` + 活跃端点索引。删除端点改为软删除（保留投递历史），列表/投递/重放均排除已删除端点；向已删除端点重放返回 `409 webhook_disabled`。

### 测试与验证

- 新增集成回归：健康聚合计数、导出取消状态机与 404/409、Webhook 软删除后历史保留与重放拒绝、`resource_id` 审计过滤与超长校验。
- QA `webhook-audit-smoke.ps1` 增加 `/ops/health` 字段断言、软删除后列表隐藏与审计关联保留断言。

## [0.9.2] - 2026-12-01

主题：关闭 SSRF 缺口、补齐导出历史与 Webhook 联动体验。

### 安全

- **Webhook SSRF 防护**：保存/修改/测试/投递四个环节都会解析目标地址，拒绝回环（生产）、私网、链路本地、CGNAT、benchmark 与未指定地址；投递使用自定义 `DialContext` 校验解析结果，DNS rebinding 也无法落到内网。开发/测试环境仍允许回环地址，方便本地接收器。
- **并发配额**：Webhook 端点 10 个上限与异步导出并发上限改为事务内 advisory lock + 计数，双请求并发无法绕过。
- **密钥轮换语义**：轮换签名密钥时把该端点 `PENDING` 投递置 `FAILED` 并提示先更新接收端再重放，避免用新密钥签旧队列导致接收端拒绝。
- **导出队列防刷**：每租户最多 3 个 `PENDING/RUNNING` 导出任务，超出返回 `409 export_limit_reached`。

### 体验与联动

- **导出历史**：新增 `GET /audit-exports?limit=`，控制台审计页展示最近导出任务（时间、格式、状态、行数/大小、下载）；刷新页面不再丢失 24 小时内的可下载文件。
- **Webhook 投递联动**：端点行新增「投递」按钮，按端点过滤最近投递并高亮当前过滤条件；修复此前状态筛选未带 `endpoint_id` 的问题。
- **停用反馈**：停用端点后提示「排队中的投递已取消」，与实际行为一致。
- **测试投递**：控制台直接显示 `HTTP <code>` 失败原因。

## [0.9.1] - 2026-12-01

主题：审计修复与并发/安全加固（v0.9.0 审计发现项全部关闭）。

### 正确性修复

- **Webhook 投递锁**（迁移 `0013_webhook_delivery_locks.sql`）：dispatcher 在事务内 `FOR UPDATE OF d SKIP LOCKED` 领取并持久化 `locked_at`/`locked_by`，HTTP 期间保持租约；多实例不再重复投递同一行，崩溃 worker 的过期租约（10 分钟）可被回收。
- **后台任务崩溃回收**：`RUNNING` 且锁超过 15 分钟的任务可被重新领取，不再永久卡死；仍受 `max_attempts` 约束。
- **停用端点立即生效**：`PUT /webhooks/{id}` 置 `enabled=false` 时把该端点 `PENDING` 投递置为 `FAILED`（`last_error=endpoint disabled`），dispatcher 也只领取启用端点；重新启用后可显式重放。
- **测试投递失败原因**：非 2xx 的 `POST /webhooks/{id}/test` 现在返回 `error: "HTTP <code>"`，不再只有状态码。
- **Webhook 审计资源类型**：`WEBHOOK_*` 事件的 `resource_type` 由 `operator_user` 修正为 `webhook`（重放为 `webhook_delivery`），审计筛选/导出语义正确。
- **导出结果容错**：数据库中的结果 JSON 损坏时，状态接口降级为 `FAILED` + `last_error`，不再 500。
- **异步导出行数上限**：单任务上限 200000 行，超限任务失败并提示缩小时间范围，避免 worker 内存/磁盘被单租户打爆；导出文件仍由 `maintenance` 在 24 小时后按孤儿文件清理。

### 测试与验证

- 新增集成回归：投递锁租约/过期回收、并发 dispatcher 恰好一次、停用取消、审计资源类型、卡死任务回收。
- 新增压测（`-tags=integration,stress`）：300 条投递 × 4 dispatcher、40 个导出任务 × 4 worker，验证恰好一次与吞吐。
- 新增 `scripts/qa/webhook-audit-smoke.ps1`（并入 `run-all.ps1`，共 5 套）与 `scripts/qa/security-smoke.ps1`（认证绕过、输入校验、密钥泄露、超大请求体、登录限流）。

## [0.9.0] - 2026-11-30

主题：规模化与集成（出站 Webhook、异步任务与审计导出、可选 Redis 共享限流）。

### 出站 Webhook

- 迁移 `0011_outbound_webhooks.sql`：`webhook_endpoints`（租户最多 10 个，secret 用 AES-GCM 加密存储）与 `webhook_deliveries`（PENDING/DELIVERED/FAILED/DEAD 重试队列）。
- 新增运营 API（`webhook.read` / `webhook.manage`）：`GET/POST /webhooks`、`PUT/DELETE /webhooks/{id}`、`POST /webhooks/{id}/rotate-secret`、`POST /webhooks/{id}/test`、`GET /webhooks/deliveries`、`POST /webhooks/deliveries/{id}/replay`；secret 仅在创建与轮换时返回一次。
- 事件 `refund.applied`、`ticket.created`、`ticket.replied` 在业务事务内入队（回滚不产生投递）；投递带 `X-NOVER-Signature: sha256=<HMAC(timestamp+"."+body)>` 与事件/投递/时间戳头。
- 投递 worker 每 5 秒领取到期任务，2xx 即送达；失败按 30s/2m/10m/1h/6h 退避，第 5 次进入死信，支持控制台重放；`POST /webhooks/{id}/test` 同步测试并回显状态码。
- 控制台新增「出站 Webhook」页：端点增删改、启停、轮换密钥、测试、最近投递与重放。
- 新增权限 `webhook.read` / `webhook.manage`：租户 OWNER/ADMIN 与平台所有者拥有，FULFILLMENT/ANALYST 不可见。

### 异步任务与审计导出

- 迁移 `0012_background_jobs.sql`：`PENDING/RUNNING/DONE/FAILED` 任务表，`FOR UPDATE SKIP LOCKED` 领取，失败按 30s/1m/2m 退避（上限 10m）。
- 新增 `POST /audit-exports`（202，`{format,from?,to?}`）、`GET /audit-exports/{id}`、`GET /audit-exports/{id}/download`（`audit.read`）：后台生成 CSV/JSON 写入 `STORAGE_DIR/tenants/{tenant}/exports/`，24 小时过期，下载名与同步导出一致。
- 同步 `/audit-events/export` 契约不变（默认 1000/上限 5000）；异步任务不设 5000 行上限。
- `cmd/api` 启动任务 worker；控制台审计页新增「后台生成大导出」，2 秒轮询并展示失败原因。

### 可选 Redis 共享限流

- 新增 `REDIS_URL`（可选，`redis://[:password@]host:port[/db]`）：配置后兑换、运营登录、MFA、邀请/重置、上传、票据、加入申请的限流计数跨实例共享；未配置与 v0.8.0 行为一致。
- 内置最小 RESP2 客户端（零三方依赖），连接 2s / 命令 1s 超时；Redis 不可用时回退进程内限流并只记录一次 warning，冷却 30s，业务不失败。
- `/readyz` 在配置 Redis 时附带 `redis: ok|unavailable`，不影响就绪判定；阈值、错误码与 `Retry-After` 不变。

### 测试与文档

- 新增单测：Webhook URL/签名/payload/退避表、任务 payload/文件名/过期、RESP 客户端与内存/Redis 限流器、配置校验。
- 新增集成：`TestIntegrationWebhooks`（签名校验、失败重试→DEAD、重放→DELIVERED、跨租户隔离）、`TestIntegrationAuditExportJob`（任务→DONE→下载、跨租户/过期 404、权限）。
- 全量 `go test ./...`、`go test -tags=integration ./...`、`web`/`console` 构建通过；新增 [docs/audit-2026-11-30-v0.9.0.md](docs/audit-2026-11-30-v0.9.0.md) 与 [docs/v0.9.0-plan.md](docs/v0.9.0-plan.md)。
- 新增错误码：`invalid_webhook`、`webhook_not_found`、`webhook_limit_reached`、`export_not_found`。

## [0.8.0] - 2026-11-30

主题：存储与安全加固（上传校验、租户隔离矩阵、审计导出、强制 MFA、令牌轮换）。

### 上传安全

- 交付文件上传改为扩展名白名单 + 文件魔数校验：PNG/JPEG/WebP/GIF、PDF/TXT/MD/CSV/JSON/EPUB、ZIP/APK/IPA/WHL/7Z/RAR/GZ/TAR、EXE/MSI/DMG/PKG、PS1/SH/BAT/CMD；未知扩展名返回 `415 asset_type_unsupported`，内容与扩展名不符返回 `415 upload_type_mismatch`。
- ZIP 家族（zip/apk/ipa/whl/epub）检查中央目录：条目 ≤1000、单条目解压 ≤512 MiB、总量 ≤1 GiB、压缩比上限，拒绝绝对路径、`..`、反斜杠、盘符与符号链接，违规返回 `400 upload_archive_rejected`；只读中央目录，不做实际解压。
- 工单附件复用同一套魔数与 ZIP 校验，附件白名单与错误码保持 v0.7.0 语义（额外使用 `upload_type_mismatch` / `upload_archive_rejected`）。
- 上传先落临时文件，校验通过后才 rename 到最终存储键；失败清理临时文件，不产生孤儿或半成品。

### 存储清理

- `cmd/maintenance` 的引用集合纳入 `support_ticket_attachments.storage_key`，孤儿工单附件按既有 24 小时规则清理；摘要新增 `orphan_support_attachments`，人类可读输出同步。
- 仍默认 dry-run，需 `-apply` 才删除。

### 租户隔离负向矩阵

- 新增 `TestIntegrationSecurityMatrix`：两个独立租户下覆盖商品创建/修改/状态、版本发布、文件删除、兑换码退款、工单读取/回复、附件下载、通知列表/已读、下载追踪、审计列表/导出，全部要求跨租户 404 且数据未被修改。
- 矩阵验证审计导出只含会话租户事件，CSV 表头/转义/文件名、JSON 边界与非法参数 `400 invalid_audit_export`。

### 审计导出

- 新增 `GET /api/v1/cp-7f3c/audit-events/export?format=csv|json&from=&to=&limit=`（`audit.read`）：默认 CSV、默认 1000 行、上限 5000，RFC3339 时间范围，按会话租户与时间倒序。
- CSV 为 `text/csv; charset=utf-8`，表头 `created_at,actor,action,resource_type,resource_id,metadata_json`，`Content-Disposition` 带日期文件名；JSON 返回 `{items,total,from,to}`。
- 控制台审计页新增「导出 CSV」「导出 JSON」，按响应头文件名下载，失败展示后端错误。

### 强制 MFA 与令牌轮换

- 迁移 `0010_tenant_require_mfa.sql`：`tenants.require_mfa`（默认 `false`，老部署行为不变）。
- 新增 `GET/PUT /api/v1/cp-7f3c/security`（`settings.read` / `settings.manage`）：读取当前租户策略与操作者 MFA 状态；开启时若操作者本人未启用 MFA 返回 `409 mfa_required_self`；缺字段 `400 invalid_security_settings`；写审计 `TENANT_SECURITY_UPDATED`。
- 开启后未启用 MFA 的成员登录返回 `403 mfa_enrollment_required` 且不创建会话；已启用 MFA 的成员流程不变。
- 运营令牌验签支持 `OPERATOR_TOKEN_KEY_PREVIOUS` 双密钥窗口（非空需 ≥32 字符），用于轮换；控制台「账户与安全」新增强制 MFA 开关。

### 测试与文档

- 新增 `upload_guard_test.go`、`audit_export_test.go`、`integration_security_test.go`、`security_settings_test.go`、`integration_security_settings_test.go`，扩展 support/maintenance/config 测试。
- 单元 + 全量集成测试通过；`web`/`console` 构建通过；README、API、架构、运维、路线图、AGENTS、环境变量示例与 CHANGELOG 同步；新增 v0.8.0 计划与审计。

### 兼容性说明

- 交付文件扩展名收窄为白名单：`.exe/.msi/.dmg/.pkg/.7z/.rar` 等已覆盖，但自定义二进制扩展名会被 `415 asset_type_unsupported` 拒绝；需要时在白名单增加类型与魔数。
- `dmg/pkg` 与脚本类不强制魔数（仅扩展名把关）；ZIP 只读中央目录、不解压。
- 租户默认不强制 MFA，登录行为与 v0.7.0 一致；`require_mfa` 开启后仅影响未配置 MFA 的成员。
- 审计导出为新增只读端点，不影响既有审计列表。

### 未包含

- S3/MinIO 接入（仍为可选备用，本地存储为唯一必需后端）、异步病毒扫描、RLS 全面改造、Passkey/WebAuthn、SBOM、K8s 部署。

## [0.7.0] - 2026-11-30

主题：自助与触达（工单附件与 SLA、站内通知中心、目录搜索）。

### 工单附件与 SLA

- 新增迁移 `0008_support_attachments_sla.sql`：工单增加 `first_response_due`（24h）、`resolve_due`（72h）、`first_responded_at`，历史工单自动回填；新增 `support_ticket_attachments`（级联随工单删除）。
- 买家 `POST /api/v1/support/tickets/{id}/attachments`、运营 `POST /api/v1/cp-7f3c/support/tickets/{id}/attachments`：multipart 单文件 ≤10 MiB，允许 PNG/JPEG/PDF/TXT/ZIP，每单最多 10 个；买家限流 10 次/小时/凭证，运营 30 次/小时/会话。
- 下载：买家 `GET /api/v1/support/attachments/{id}`（交付令牌鉴权）、运营 `GET /api/v1/cp-7f3c/support/attachments/{id}`（`support.read`），流式响应带 `Content-Disposition`、`nosniff`、`no-store`。
- 存储继续使用 `STORAGE_DIR` 本地私有卷，键为 `tenants/{tenant_id}/support/{ticket_id}/{attachment_id}`；原文件名只作展示，不进入路径。
- 工单详情返回 `attachments` 与每条消息的 `attachments`；运营首次回复写入 `first_responded_at`，控制台展示首响/解决截止与逾期标记。

### 运营通知中心

- 新增迁移 `0009_operator_notifications.sql`：`operator_notifications` 表 + 四个触发器（工单创建、买家回复、Webhook 退款收权、下载失败），只写站内通知，不做外发。
- 新增 `GET /api/v1/cp-7f3c/notifications?unread_only=&limit=&offset=` 与 `POST /api/v1/cp-7f3c/notifications/read`（`activity.read`），返回未读数并支持按 ids 或全部标记已读。
- 控制台顶栏新增铃铛：未读徽标（>99 显示 99+）、60 秒轮询、展开最近 10 条、点击跳转售后工单/下载追踪、全部已读。

### 公开目录搜索

- `GET /api/v1/products` 与 `/api/v1/spaces/{slug}/products` 支持 `q`（1–60 字符，名称+短描述，转义 `%`/`_`/`\`）、`sort=latest|name`、`update_policy` 白名单；非法值返回 `400 invalid_product_filter`。
- 用户端目录页新增搜索框（300ms 防抖 + `?q=` 同步）、排序下拉、更新策略筛选与清空筛选；移动端搜索框独占一行。
- `latest` 排序使用该商品最新 `PUBLISHED` 版本的 `published_at`（`NULLS LAST`），再按商品创建时间兜底；响应结构与可见性不变，不加分页。

### 存储决定

- 本版本继续以项目本地私有存储为唯一必需后端；S3/MinIO 仅作为后续可选备用适配写入路线图，不引入对象存储依赖、不做双写。镜像与 `STORAGE_DIR` 卷语义不变。

### 测试与文档

- 新增/扩展测试：附件文件名清洗、类型白名单、数量上限与 `Content-Disposition` 编码；集成测试覆盖上传→下载字节一致→关闭后拒绝→SLA 首响标记；通知触发器与已读接口集成测试；目录筛选参数与 SQL 参数化测试。
- 版本号 `0.7.0`；README、API、架构、路线图、环境变量示例与 CHANGELOG 同步；新增 v0.7.0 审计。

### 兼容性说明

- 工单详情新增 `attachments`、SLA 字段；旧客户端可忽略。附件接口为新增路径，不影响既有调用。
- 目录筛选为可选查询参数，不带参数时行为与 v0.6.0 一致（默认最新排序）。
- 通知由触发器产生，不改变工单/退款/下载的既有响应与状态机。

### 未包含

- SMTP/IM/通用 Webhook 外发通知、通知偏好与投递重试。
- S3/MinIO 适配、上传病毒扫描、工单自动分派与 SLA 可配置。
- 买家账号体系、兑换码自助找回、多语言与租户品牌化。

## [0.6.0] - 2026-11-30

主题：可运营 · 可信交付（售后工单、外部退款 Webhook、下载追踪与更新提示）。

### 售后工单

- 买家在交付页使用 `access_token` 直接创建工单、查看对话并追加回复；类别 `DOWNLOAD` / `LICENSE` / `REFUND` / `OTHER`，主题 1–120 字符、正文 1–4000 字符；创建 5 次/小时/凭证、回复 20 次/小时/凭证。
- 新增运营端点 `GET/POST/PATCH /api/v1/cp-7f3c/support/tickets[...]`，按状态筛选并返回 OPEN/PENDING/RESOLVED/CLOSED 计数；回复 `OPEN → PENDING`，买家回复 `RESOLVED → OPEN`，`CLOSED` 拒绝继续回复（`ticket_closed`）。
- 新权限点 `support.read` / `support.manage`：OWNER/ADMIN/FULFILLMENT 可管理，EDITOR/ANALYST 只读；所有创建、回复与状态变更写入租户审计（`TICKET_CREATED` / `TICKET_REPLIED` / `TICKET_STATUS_CHANGED`）。

### 外部退款 Webhook

- 新增 `POST /api/v1/integrations/refunds`：`X-Nover-Signature: t=<unix>,v1=<hex>`（HMAC-SHA256 over `t.body`，±300 秒时间窗）、`X-Nover-Event-Id` 幂等；按 `order_ref` 将兑换码置 `REFUNDED`、权益置 `REVOKED`。
- 新增 `REFUND_WEBHOOK_SECRET` 环境变量：为空时端点返回 404，长度不足 32 字符时拒绝启动；请求体 1 MB 上限、60 次/分钟/IP 限流。
- `redeem_codes` 新增 `refund_source`（`MANUAL` / `WEBHOOK`）、`refund_reason`、`refunded_at`；新增 `refund_webhook_events` 台账（APPLIED/DUPLICATE/IGNORED/FAILED，保留原始载荷）；活动接口返回退款来源字段。

### 下载追踪与更新提示

- 下载票据与下载事件新增 `marker`（`NV` + 20 位小写十六进制 HMAC 派生，不包含票据 token）与 `request_id`；票据响应返回 `marker`，下载响应带 `X-Download-Marker`。
- 新增买家 `GET /api/v1/delivery/downloads`（最近下载与追踪码）与运营 `GET /api/v1/cp-7f3c/downloads`（按 marker/权益筛选，`activity.read`）；交付页与用户端新增下载历史面板，控制台新增「下载追踪」视图。
- 交付响应新增 `updates`：权益范围内可用的后续已发布版本（版本号、changelog、发布时间），用户端展示更新提示。

### 数据库与迁移

- 新增迁移 `0005_support_tickets.sql`、`0006_refund_webhook.sql`、`0007_download_traceability.sql`；全部向后兼容（新列可空或带默认值，旧数据无需回填）。
- 迁移版本上限变为 `0007`；升级前建议备份数据库，启动 API 自动应用。

### 测试与文档

- 新增真实 PostgreSQL 集成测试：售后工单完整闭环（创建/回复/解决/重开/关闭/拒绝）、Webhook 验签与幂等、下载追踪；集成测试清理逻辑覆盖新表。
- 版本号 `0.6.0`；README、API、架构、路线图、环境变量示例与 CHANGELOG 同步；新增 v0.6.0 审计。

### 兼容性说明

- 手工退款响应不变，但退款后活动条目新增 `refund_source` 等字段；客户端可忽略未知字段。
- 交付响应新增 `updates`（始终为数组，无更新时为空数组）；票据响应新增 `marker`。
- 未配置 `REFUND_WEBHOOK_SECRET` 时外部退款端点不存在（404），不影响既有兑换、交付与手工退款。

## [0.5.0] - 2026-11-19

主题：可升级部署与测试体验。

### 升级与迁移

- 新增 `nover-migrate` CLI：`-status`（只读迁移计划）、`-apply`（单事务应用）、`-json`；Docker 镜像同时包含该命令，Compose 新增 `ops` profile 的 `migrate` 服务。
- `/api/v1/meta` 增加 `schema_version`；新增运营端点 `GET /api/v1/cp-7f3c/system/status`，返回版本/提交/环境、运行时长、数据库延迟、迁移 applied/pending/latest 与存储可写性。
- 控制台“部署设置”新增系统状态卡；`pending > 0` 时醒目提示迁移待处理。用户端页脚与控制台顶栏显示构建版本。
- 新增 `scripts/ops/upgrade.ps1` 本地升级/回滚：预检、自动备份、记录并打 `:previous` 镜像标签、构建启动、就绪等待、系统状态摘要；支持 `-DryRun` / `-BackendOnly` / `-SkipBackup` / `-Rollback`。
- Compose 为 web/console 增加 Nginx 健康检查，并等待 api healthy 后启动。
- 新增 [docs/upgrade.md](docs/upgrade.md)：升级前检查、一键升级、回滚、手工迁移、升级后验证与故障处理。

### 测试体验

- 新增真实 PostgreSQL 集成测试（`//go:build integration`）：迁移、登录、商品/版本/文件上传、兑换、交付、下载、退款、邀请、MFA 两步登录、系统状态。
- 新增 CI 集成测试 job（PostgreSQL 17 service）；`scripts/verify.ps1` 新增 `-Integration` 与 `-ReportPath`（JSON 报告）。
- `scripts/ops/README.md` 补充升级/回滚与迁移状态说明。

### 体验与文档

- 版本号 `0.5.0`；README/API/架构/开发/运维/路线图/AGENTS/CHANGELOG 同步；新增 v0.5.0 审计。
- 升级界面：控制台系统状态卡、迁移待处理提示、版本展示。

### 升级说明

- 本版本无数据库结构变更（迁移仍为 `0001`–`0004`），升级只需重建镜像并重启；已有数据与权益不受影响。
- 升级前建议执行 `scripts/ops/upgrade.ps1 -DryRun` 并确认备份；回滚只回退镜像，数据库迁移需用备份恢复。

### 未包含

- 自动回滚数据库迁移、蓝绿/多实例滚动升级。
- 真实备份恢复/升级回滚演练、告警/追踪、RLS、S3/扫描。

## [0.4.0] - 2026-11-19

主题：可信身份 · 体验打磨。

### 身份与安全

- 运营账号支持可选 **TOTP 两步验证**（SHA-1 / 6 位 / 30 秒，允许 ±1 窗口）：设置返回 secret、otpauth URI 与 10 个一次性恢复码；验证码通过后启用；登录改为两步（challenge token 5 分钟有效），支持恢复码登录；关闭需密码 + 验证码/恢复码。
- TOTP secret 使用由 `OPERATOR_TOKEN_KEY` 派生的 AES-GCM 密钥加密存储；恢复码只保存 SHA-256 哈希且一次性使用。
- 新增**一次性成员邀请**：OWNER/ADMIN 创建邀请后获得一次性 token 与链接，成员在控制台 `accept` 页设置密码后账号激活；支持查看/撤销未使用邀请；过期/撤销后可重新邀请。
- 新增**管理员密码重置链接**（2 小时有效）：成员设置新密码后递增 `token_version` 并撤销其全部会话。
- 系统不发送邮件，邀请/重置链接由运营者线下传递；`POST /members` 直接创建成员保留为兼容入口。
- 新增错误码与审计事件：`invalid_mfa_code`、`mfa_challenge_invalid`、`invalid_invitation`、`invitation_expired`、`MFA_ENABLED`、`MFA_DISABLED`、`MFA_RECOVERY_USED`、`MEMBER_INVITED`、`INVITATION_ACCEPTED`、`PASSWORD_RESET_COMPLETED`。

### 运维与 DX

- 新增 `GET /metrics` Prometheus 文本指标（按路由的请求计数、in-flight、运行时长、构建信息）；指标抓取自身不计入统计。
- 新增 `scripts/ops/backup.ps1`、`restore.ps1` 与说明：数据库 dump + 私有卷归档 + manifest 校验和，恢复必须显式确认；默认支持 dry-run。
- 新增 [docs/design-system.md](docs/design-system.md)：颜色/字体/间距/组件/动效/可访问性与页面视觉验收清单。
- 新增第四套跨平台冒烟 `identity-mfa-invitation-smoke.ps1`（PowerShell 内置 TOTP 实现与 RFC 自检），并纳入 `run-all.ps1`。

### 用户体验与视觉

- 用户端：商品效果图光箱（键盘/焦点管理/reduced-motion）、目录/详情/交付骨架屏、Toast 通知、空状态插画、按钮/卡片/移动端视觉打磨。
- 控制台：两步登录与 MFA 设置/关闭界面、邀请成员与重置密码链接生成/复制、公开 `accept` 设置密码页（支持深链/刷新）、全局 Toast、加载骨架屏、移动端导航与视觉统一。
- 可访问性：新光箱/Toast/接受页均支持键盘、`aria-live`/`aria-modal` 与焦点回归；持续保持品牌 token 与深浅色对比度。

### 工程

- 迁移 `0004_mfa_and_invitations.sql`：`operator_users` MFA 列与 `operator_invitations` 表/索引。
- 新增 `internal/totp`（含 RFC 6238 向量测试）、`internal/metrics` 与相应单元测试；后端测试函数进一步增加。
- 登录限流保持 30 次/分钟，新增 MFA 验证（20 次/分钟）、邀请/重置创建（30 次/小时）、邀请接受（10 次/小时）限流。
- 版本号 `0.4.0`；文档（API/架构/产品定义/路线图/运维/开发/AGENTS）同步。

### 升级说明

- 升级无需手工迁移：启动自动应用 `0004`。MFA 默认关闭，历史账号行为不变。
- 不发送邮件；邀请/重置链接由运营者复制线下传递。
- 启用 MFA 前请保存恢复码；丢失验证器与恢复码后当前版本没有后台强制重置入口，需要数据库级运维介入。

### 未包含

- Passkey/WebAuthn、强制 MFA 策略、邮件通知。
- RLS、跨租户负向矩阵全覆盖、S3/上传扫描、告警/追踪、多实例共享限流、外部退款同步。

## [0.3.0] - 2026-11-19

主题：可运营闭环（商品资料 v2、退款售后、成员与账户安全、租户审计）。

### 商品与交付

- 商品新增结构化资料：`highlights`（≤8 条）、`license_terms`、`requirements`、`support_period`。
- 新增商品级更新策略 `LIFETIME / TILL_DATE / CURRENT_ONLY` 与截止时间；签发兑换码时快照、兑换时复制到权益，交付列表与下载票据按策略过滤后续版本（起始版本始终可见）。
- 新增独立公开详情接口 `GET /api/v1/products/{id}` 与空间版 `GET /api/v1/spaces/{slug}/products/{id}`。
- 用户端详情页展示亮点、授权、技术要求、支持期与更新策略；交付页展示权益更新范围与策略文案。

### 运营与售后

- 新增手工退款：兑换码标记 `REFUNDED`、权益立即 `REVOKED`，退款原因写入审计；重复退款返回 409。
- 新增成员管理：OWNER/ADMIN 可创建成员（ADMIN/EDITOR/FULFILLMENT/ANALYST）、调整角色与状态；暂停成员会撤销其会话；不能修改自己或 OWNER。
- 新增账户安全：修改密码（保留当前会话、撤销其他设备）、会话列表、撤销单个会话、撤销其他设备。
- 新增租户审计日志 API 与控制台视图：支持 action/resource_type 筛选、分页加载更多、元数据展开。
- 新增 `member.manage` 与 `audit.read` 权限点。

### 控制台与用户端

- 控制台新增“账户与安全”“审计日志”视图与 hash 深链；商品编辑新增资料与更新策略区块；兑换记录支持退款；成员视图支持创建、改角色、暂停/启用。
- 用户端商品详情页接入独立详情接口，新增结构化资料区块；交付页展示更新策略与权益范围。

### 工程与文档

- 新增迁移 `0003_product_profile_and_accounts.sql`（商品资料列、码/权益策略快照列、审计查询索引、演示资料）。
- 登录限流调整为 30 次/分钟/IP；新增冒烟脚本 `operator-capabilities-smoke.ps1` 并纳入 `run-all.ps1`；PowerShell JSON 请求体统一 UTF-8，修复中文在 Windows PowerShell 5.1 下的乱码。
- 更新 API、架构、产品定义、路线图、README、AGENTS、开发/运维文档与 `docs/audit-2026-11-19-v0.3.0.md`。

### 验证

- `go vet ./...`、`go test ./...` 通过（45 个测试函数）。
- `web/`、`console/` 构建通过；`scripts/verify.ps1` 全量通过。
- 三套业务冒烟全部 `pass: true`：版本权益、租户交付、运营能力（资料/退款/成员/改密/会话/审计）。
- 迁移 `0003` 在历史库成功应用；回归冒烟未破坏既有兑换/交付/额度行为。

### 升级说明

- 升级无需手工迁移：启动自动应用 `0003`。历史权益 `update_policy` 为 NULL 时按 `LIFETIME` 处理。
- 新增字段均向后兼容；旧前端缺少字段时隐藏新 UI。
- 新增错误码：`code_not_refundable`、`invalid_member`、`member_exists`、`member_not_found`、`member_self_forbidden`、`member_owner_protected`、`invalid_password`、`invalid_current_password`、`session_not_found`、`invalid_audit_filter`。

### 未包含

- MFA/Passkey、邀请邮件、密码重置、RLS、跨租户负向矩阵全覆盖。
- 外部平台退款自动同步、S3/扫描、备份恢复自动化、指标告警。
- 商品目录卡片消费新资料字段、多语言、ReactBits 组件。

## [0.2.0] - 2026-11-19

主题：工程收口、运营可用性、开发者与智能体体验。

### 工程与可靠性

- 数据库改为**版本化迁移**：`server/internal/db/migrations/NNNN_*.sql`，启动时按版本顺序在事务内应用，`schema_migrations` 记录校验和；历史幂等 schema 安装自动识别为基线，已发布迁移被修改时拒绝启动。
- 新增维护命令 `cmd/maintenance`：清理过期/撤销会话、过期下载票据、标记过期兑换码与权益、删除无引用超过 24 小时的私有文件与空目录；默认 dry-run，`-apply` 才执行，支持 `-json`。
- Compose 新增 `ops` profile 的 `maintenance` 服务，API 增加健康检查与构建元数据参数。
- 新增结构化请求日志（`request_id`/`method`/`path`/`route`/`status`/`duration_ms`/`ip`）与响应头 `X-Request-Id`；健康检查不写访问日志。
- 新增公开 `GET /api/v1/meta`，返回版本、提交、构建时间与环境。
- 限流响应统一返回 `429` + `Retry-After` 秒数；兑换、登录、上传、票据、加入申请均生效。
- `GET /api/v1/cp-7f3c/activity` 支持 `limit`/`offset` 分页并返回 `total`/`has_more`，非法参数返回 `invalid_pagination`。
- `GET /api/v1/delivery` 新增 `max_downloads`、`downloads_used`，方便前端展示下载额度。
- 申请审核状态机收紧：对已通过/已拒绝的申请重复执行相同审核动作返回 `409 application_status_conflict`。

### 用户体验（UX）

- 双端可访问性基线：跳过导航链接、主内容焦点管理、全局 `:focus-visible` 样式（浅/深色）、`aria-pressed`/`aria-live`/`aria-hidden` 语义、`StatusMessage` 播报策略。
- 运营控制台视图与 URL hash 深链同步（`#overview`、`#products`、`#codes`、`#applications`、`#members`、`#settings`），支持前进/后退、直接访问与按视图更新页面标题。
- 用户端公开目录新增名称/简介搜索、结果计数、清空与空结果状态。
- 交付页展示下载额度（已用/总量/剩余）并在耗尽时禁用下载；有效期展示“还剩 N 天/已过期”；行级下载进行态；SHA-256 复制支持失败提示与读屏播报。
- 双端 API 客户端解析 `Retry-After` 并在 429 时提示“请 N 秒后重试”；网络异常转换为友好中文错误。

### 开发者体验（DX）

- 新增 `.github/workflows/ci.yml`：提交卫生检查、Go vet/test/build、双端构建 matrix、Docker Compose 端到端冒烟。
- 新增 `scripts/verify.ps1` / `scripts/verify.sh` 一键验证与 `scripts/qa/run-all.ps1` 冒烟汇总。
- 两套业务冒烟脚本改为跨平台（Windows PowerShell 5.1 / PowerShell 7 / Linux）：multipart 上传改用 curl，不再依赖 `Invoke-RestMethod -Form`；新增下载额度断言。
- 新增 `.gitattributes`、`.editorconfig`、PR 模板，统一 LF、缩进与 PowerShell UTF-8 BOM 约定。
- 新增[开发指南](docs/development.md)、[运维手册](docs/operations.md)、[API 说明](docs/api.md)，更新 README、架构与路线图。

### 智能体体验（AX）

- 新增根目录 [AGENTS.md](AGENTS.md)：仓库地图、端口、命令、关键不变量、新增 API/页面/迁移的标准步骤、错误码约定与测试要求。
- 新增构建信息端点与结构化访问日志，便于智能体在运行时确认版本、关联请求与定位问题。
- 冒烟与验证脚本提供稳定、非交互、可机器解析（JSON/退出码）的反馈。

### 验证

- `go vet ./...`、`go test ./...` 通过（41 个测试函数，新增迁移、维护、限流、分页、请求中间件与构建信息测试）。
- `web/`、`console/` 的 `npm run build` 通过（TypeScript + Vite）。
- `scripts/verify.ps1` 全量 8/8 通过；两套业务冒烟均 `pass: true`，含下载额度 `10 / 0 → 1` 断言。
- 迁移：历史库自动基线并应用 `0002`；全新库应用 `0001` + `0002` 并生成演示数据。
- 维护命令对运行库 dry-run：过期会话 52、过期权益 1、空目录 19（未执行删除）。
- 限流：连续失败登录第 9 次起返回 `429` 且 `Retry-After: 60`。

### 升级说明

- 升级到本版本无需手工迁移：首次启动自动识别历史 schema 并记录基线，然后应用新迁移。
- 新增字段与端点均为向后兼容；旧前端可继续工作（交付额度字段缺失时隐藏）。
- 构建元数据可通过 `APP_VERSION`、`GIT_COMMIT`、`BUILD_TIME` 注入，缺失时显示 `dev/unknown`。
- `server/internal/db/schema.sql` 已移除，结构入口改为 `server/internal/db/migrations/`。

### 未包含

- RLS、MFA/TOTP/Passkey、邀请设密、密码重置、全设备会话管理。
- S3 对象存储、上传病毒扫描、归档检查、对象存储生命周期。
- 自动化备份/恢复与租户级数据导出。
- 指标、追踪、告警、Redis 共享限流与多实例部署验证。
- 退款联动、买家自助查询、商品结构化资料（亮点/授权/支持期）、搜索筛选与多语言。
