# 技术架构

## 1. 总体结构

MVP 采用模块化单体，避免把兑换、权益和下载拆成多个服务后引入分布式一致性问题。

```text
Browser
  │
  ├── Storefront React :45173（公开商品、兑换、交付、加入申请）
  ├── Console React    :46173（运营登录与控制面）
  │       └── TypeScript + Tailwind + anime.js / GSAP（表现层动效）
  │
  └── HTTPS API :48080
          │
          └── Go API
              ├── Operator Auth / Workspace
              ├── Product / Release
              ├── Redeem / Entitlement
              ├── Download Ticket
              ├── Rate Limit / Idempotency
              └── Audit Log
                    │
                    ├── PostgreSQL
                    ├── Redis（按需）
                    ├── private-assets 本地卷（MVP）
                    └── S3 兼容私有对象存储（可选备用，默认使用本地卷）
```

### 部署与租户模型

当前 NOVER 仍以**单实例、自托管**为默认部署，但已有基础多租户商品与交付流程。数据库账号、租户成员关系、平台/租户角色、后端权限点和可撤销会话已实现；核心业务表有 `tenant_id` 作用域和核心关系复合外键。公开加入申请会创建独立的待审租户与只读账号，审核后激活 OWNER 商品权限。商户目录与凭证交付可用，RLS、邀请设密、MFA、配额和租户域名仍待完成，尚未达到生产级 SaaS 标准。完整迁移见 [运营控制台与 SaaS 设计](admin-saas-design.md)。

如果后续提供平台托管版，需要先完成以下改造，而不是只增加一个“商户”表：

- 所有商品、图片、资产、兑换码、权益、下载和审计记录加入不可为空的 `tenant_id`；
- 所有查询、唯一键、事务和对象存储路径强制租户作用域，并增加越权测试；
- 增加租户、成员、邀请、角色和细粒度 RBAC，区分平台管理员与租户运营者；
- 增加套餐、配额、计量、账单、停服与数据导出规则；
- 增加租户域名、品牌、邮件和存储命名空间；
- 增加租户感知的限流、审计、备份恢复、删除和平台运维面板。

在这些基础完成之前，推荐保持“一次部署服务一个团队”，不在同一数据库中手工混放多个卖家数据。

## 2. 推荐技术基线

### 前端

| 层 | 默认选择 | 原因 |
| --- | --- | --- |
| 构建 | Vite | 与 Go API 解耦，开发和部署简单 |
| 路由 | React Router | 兑换、交付和管理后台有明确页面边界 |
| 数据请求 | TanStack Query | 缓存、重试和失效策略不散落在组件中 |
| 校验 | Zod | 对 API 输入和表单输入做运行时校验 |
| 样式 | Tailwind CSS | 与 NOVER 视觉 token 和响应式约束匹配 |
| 组件 | 本地组件；ReactBits 作为参考 | 只引入来源、许可证和维护成本明确的组件 |

ReactBits 是可复制组件集合，不是本 MVP 使用的 npm 运行时依赖。当前品牌图形和业务控件由本地组件实现；后续选用具体 ReactBits 组件时，再复制到仓库并记录来源及许可证。

### Go 后端

| 层 | 默认选择 | 原因 |
| --- | --- | --- |
| HTTP | `go-chi/chi` | 轻量、贴近标准库，适合模块化单体 |
| PostgreSQL | `pgx` | 原生协议能力完整，连接池和事务控制清晰 |
| 查询 | MVP 使用 `pgx` 参数化 SQL；后续可评估 `sqlc` | 当前 schema 和查询规模较小，先保持 SQL 直接可审查 |
| 迁移 | 内嵌版本化迁移（`migrations/*.sql` + `schema_migrations` 校验和） | 历史安装自动识别基线，结构演进可审计、可回滚 |
| 日志 | `log/slog` | 标准库结构化日志，减少基础依赖 |
| 配置 | 环境变量 + typed config | 适合 Docker Compose 和生产密钥注入 |

如果团队更熟悉 Gin 或 Echo，可以替换 HTTP 层；但不要同时引入多个 Web 框架。第一版优先选择 `chi`，保持业务代码接近标准库。

## 3. 前端约定

两个前端独立组织。用户端构建不得引用控制台源文件或运营 API：

```text
web/src/
  App.tsx             公开应用壳层
  features/redeem/    兑换与商品详情
  features/delivery/ 交付空间和下载
  features/join/      运营账号申请与控制台外链
  lib/api.ts          只包含公开 API

console/src/
  App.tsx             独立控制台壳层
  features/admin/     非标入口 /ops-7f3c 下的运营工作区
  lib/api.ts          运营登录、会话和受保护资源 API
  lib/routes.ts       构建期运营 Web/API 路径
```

约定：

- API 返回业务错误码，前端按错误码显示用户可理解的提示。
- 兑换和下载页面不依赖动画完成才能提交。
- 遵守 `prefers-reduced-motion`，动画降级为淡入或无动画。
- ReactBits 只引入需要的组件，避免为了视觉效果增加大量不可维护依赖。
- anime.js 和 GSAP 不同时实现同一个动效；页面级时间轴优先 GSAP，简单状态过渡优先 anime.js。
- 所有核心流程支持键盘操作、窄屏和高对比度状态。

## 4. Go 服务分层

当前 MVP 采用小型模块化单体，接口和 SQL 暂集中在 `internal/api`，配置与数据库启动位于独立包。后续在业务增大时，再按下方职责拆分：

```text
server/
  cmd/api/              进程入口
  internal/http/        路由、请求解析、响应和中间件
  internal/modules/
    products/           商品和版本
    assets/             文件元数据和对象存储
    redeem/             兑换码和幂等事务
    entitlement/        购买权益
    download/           下载票据和事件
    admin/              管理员操作
    audit/              审计日志
  internal/platform/
    db/                 PostgreSQL 连接和迁移
    cache/              Redis 接口和内存实现
    storage/           本地卷与可选 S3 适配
    clock/              可测试时间源
```

当前实现尚未拆成上述模块；本地私有存储使用 `STORAGE_DIR` 配置。v0.9.0 起 `internal/redisx`（最小 RESP2 客户端）与 `internal/ratelimit`（Memory / Redis 两种实现）提供可选共享限流：配置 `REDIS_URL` 后按 IP 计数跨实例共享，未配置或连接失败回退进程内并记录一次 warning，阈值与错误码不变。商品支持草稿、实时买家页预览、内容编辑、发布、下架和归档；版本草稿、版本文件绑定、版本发布和更新权益已实现。启动时自动执行版本化迁移（`server/internal/db/migrations/`）并记录校验和，历史幂等 schema 安装会被识别为基线；独立命令 `cmd/maintenance` 负责过期会话、票据、权益与孤儿文件清理，`cmd/migrate` 提供迁移状态与手工应用；`internal/buildinfo` 注入版本信息并通过 `/api/v1/meta` 暴露，运营端点 `/api/v1/cp-7f3c/system/status` 汇总版本、迁移状态、数据库延迟与存储可写性；每个 API 请求输出结构化访问日志并返回 `X-Request-Id`。

## 5. 当前数据库模型

```text
tenants
  id, name, slug, status, require_mfa, created_at, updated_at

schema_migrations
  version, name, checksum, applied_at

operator_users
  id, username, display_name, password_hash, platform_role, status,
  token_version, mfa_secret, mfa_pending_secret, mfa_recovery_hashes, mfa_enabled_at,
  created_at, updated_at

operator_invitations
  id, tenant_id, user_id, membership_id, kind(INVITE/PASSWORD_RESET), role,
  token_hash, created_by, expires_at, used_at, revoked_at, created_at

tenant_memberships
  id, tenant_id, user_id, role, status, created_at, updated_at

operator_sessions
  id, user_id, membership_id, tenant_id, token_version, token_hash, expires_at,
  revoked_at, created_at, last_seen_at

products
  id, tenant_id, owner_user_id, name, description, detail,
  highlights, license_terms, requirements, support_period,
  update_policy(LIFETIME/TILL_DATE/CURRENT_ONLY), update_until,
  status(DRAFT/ACTIVE/ARCHIVED), created_at

product_releases
  id, tenant_id, product_id, version, changelog, status(DRAFT/PUBLISHED/ARCHIVED),
  created_by, published_at, created_at, updated_at

product_images
  id, tenant_id, product_id, object_key, alt_text, mime_type, size_bytes, created_at

assets
  id, tenant_id, product_id, release_id, object_key, file_name, mime_type, size_bytes, sha256, created_at

redeem_codes
  id, tenant_id, product_id, release_id, code_hmac, display_suffix, status, external_order_ref,
  expires_at, access_days, max_downloads, redeemed_at, entitlement_id,
  update_policy, update_until, refund_source(MANUAL/WEBHOOK), refund_reason, refunded_at

entitlements
  id, tenant_id, redeem_code_id, product_id, release_id, access_token_hash, status, valid_until,
  max_downloads, downloads_issued, update_policy, update_until, created_at

download_tickets
  id, tenant_id, entitlement_id, asset_id, token_hash, marker, expires_at, created_at

download_events
  id, tenant_id, entitlement_id, asset_id, result, marker, request_id, created_at

refund_webhook_events
  id, event_id, tenant_id, order_ref, status(APPLIED/DUPLICATE/IGNORED/FAILED),
  reason, refunded_codes, payload_json, received_at, processed_at

support_tickets
  id, tenant_id, entitlement_id, product_id, category(DOWNLOAD/LICENSE/REFUND/OTHER),
  subject, status(OPEN/PENDING/RESOLVED/CLOSED), priority, buyer_label, requester,
  first_response_due, resolve_due, first_responded_at,
  last_message_at, created_at, updated_at

support_ticket_attachments
  id, tenant_id, ticket_id, message_id, author_kind(BUYER/OPERATOR), file_name,
  content_type, size_bytes, storage_key, created_at

support_ticket_messages
  id, tenant_id, ticket_id, author_kind(BUYER/OPERATOR), author_label, body, created_at

operator_notifications
  id, tenant_id, kind(TICKET_CREATED/TICKET_REPLIED/REFUND_APPLIED/DOWNLOAD_FAILED),
  title, body, resource_type, resource_id, read_at, created_at

admin_events
  id, tenant_id, actor, action, resource_type, resource_id, metadata_json, created_at

join_applications
  id, tenant_id, operator_user_id, organization_name, contact_name, email, desired_username, use_case,
  status, reviewer, reviewed_at, created_at, updated_at

platform_settings
  deployment_mode, storefront_url, console_url, api_base_url,
  operator_web_path, operator_api_path, updated_at
```

`redeem_codes.product_id` 标识买家购买的商品，`redeem_codes.release_id` 标识签发时选择的已发布起始版本。兑换流程将两者复制到权益；租户/商品/版本复合外键阻止跨租户、跨商品或跨版本错配。每批兑换码只对应工作台中选中的一个商品和一个起始版本。

商品版本以 SemVer 记录在 `product_releases` 中。交付文件通过 `assets.release_id` 绑定版本草稿；只有商品已发布且该版本至少有一个文件时才能发布。交付查询返回通用文件、权益起始版本，以及按权益更新策略允许的后续已发布版本。更新策略在兑换码签发时从商品快照，兑换时复制到权益：`LIFETIME` 为起始版本+之后所有已发布版本，`TILL_DATE` 额外要求发布时点不晚于 `update_until`，`CURRENT_ONLY` 仅起始版本；起始版本本身始终可见。已被兑换码引用的发布版本不能撤回，避免既有权益失去基线。

v0.6.0 新增三组运营数据：退款 Webhook 台账（`refund_webhook_events`，`event_id` 唯一即幂等键，记录 APPLIED/IGNORED/DUPLICATE/FAILED 与原始载荷）、售后工单（`support_tickets` + 追加式消息，按租户与权益索引）、下载追踪（票据与下载事件上的 `marker` 与 `request_id`）。退款来源同时写入 `redeem_codes.refund_source`（`MANUAL` / `WEBHOOK`），手工与自动退款共用同一收权语义：码 `REFUNDED`、权益 `REVOKED`、交付立即失效。

v0.7.0 在工单上增加 SLA 快照（`first_response_due` 24h、`resolve_due` 72h，运营首响写 `first_responded_at`）与附件表；附件二进制保存在本地私有卷，数据库只存元数据与对象键，原文件名仅作展示。运营站内通知由数据库触发器写入 `operator_notifications`（工单创建、买家回复、Webhook 退款收权、下载失败），不做外发，已读只写 `read_at`。

v0.9.0 新增集成数据：出站 Webhook（`webhook_endpoints` 保存加密 secret、事件订阅与最近投递状态；`webhook_deliveries` 是带 PENDING/DELIVERED/FAILED/DEAD 状态与 `next_attempt_at` 的重试队列，业务事务内入队、dispatcher 用 `FOR UPDATE SKIP LOCKED` 领取）与后台任务（`background_jobs` 保存 kind/payload/attempts/result，worker 单条领取，当前 kind 为 `AUDIT_EXPORT`）。审计异步导出文件落 `STORAGE_DIR/tenants/{tenant}/exports/`，24 小时过期，数据库只存相对路径与元数据。`webhook.read` / `webhook.manage` 为租户 OWNER/ADMIN 新增权限。

v0.9.1 增加投递租约（迁移 `0013_webhook_delivery_locks.sql`）：`webhook_deliveries.locked_at/locked_by` 由事务内领取写入，HTTP 投递期间保持；超过 10 分钟的租约视为 worker 崩溃并回收，停用端点会取消其 PENDING 投递。后台任务对 `RUNNING` 超过 15 分钟的行同样可重新领取；单个异步导出上限 200000 行。

v0.9.2 增加出站目标校验：Webhook 保存/修改/测试/投递时解析主机并拒绝私网、链路本地、CGNAT 与未指定地址（生产环境也拒绝回环与 198.18.0.0/15 fake-ip 段），投递用自定义 `DialContext` 复查解析结果以防 DNS rebinding；每租户最多 3 个并发异步导出任务。

v0.10.0 增加控制台联动数据语义：Webhook 端点改为软删除（迁移 `0014_webhook_soft_delete.sql`，`deleted_at` 保留投递历史，列表/投递/重放排除已删除端点），`GET /ops/health` 单次聚合租户内投递、导出与工单计数；审计列表支持 `resource_id` 精确过滤（迁移 `0015_audit_resource_index.sql` 增加租户内资源部分索引），供控制台 `#view?focus=id` 深链复用。

实际建表时需要加唯一约束：

- `products.id`
- `redeem_codes.code_hmac`
- `entitlements.redeem_code_id`
- `download_tickets.token_hash`

## 6. Redis 使用决策

### MVP 可不启用

单实例、低并发部署可以使用 PostgreSQL 事务和进程内限流。重启会清空进程内计数，因此安全审计以数据库事件为准，进程内状态仅承担临时限流。

### 满足以下条件再启用

- 多个 API 实例需要共享限流计数；
- 兑换接口遭遇明显的撞码流量；
- 需要跨实例幂等键、短期会话或分布式锁；
- 需要后台队列处理文件扫描、邮件或更新通知。

v0.9.0 已按上述原则实现：`ratelimit.Limiter` 是窄接口，Memory 实现保持默认，Redis 实现只替换计数后端；业务规则、阈值与错误码不感知 Redis。Redis 不可用时自动回退并冷却 30 秒，`/readyz` 仅报告 `redis` 字段而不改变就绪判定。缓存与分布式锁仍未引入。

## 7. 文件上传和下载

上传流程：

```text
管理员上传商品效果图 → 校验 JPEG/PNG、8 MB 上限和像素尺寸
→ 写入 product-images 私有卷路径 → 草稿阶段由鉴权预览路由读取
→ 商品发布后公开图片路由按商品与图片 ID 读取

管理员选择版本草稿并上传单个交付文件 → 服务端校验租户、商品与版本归属
→ 版本必须处于 DRAFT → 限制请求体和文件大小
→ 落临时文件 → 扩展名白名单 + 文件魔数校验（ZIP 家族再查中央目录）
→ 计算 SHA-256 → 校验通过后 rename 到 private-assets 卷
→ 保存文件元数据与 release_id
```

v0.8.0 起上传做内容校验：扩展名白名单 + 魔数（PNG/JPEG/WebP/GIF/PDF/ZIP/7z/RAR/GZ/TAR/EXE/MSI 等），ZIP 家族检查条目数、解压总量、压缩比、路径穿越与符号链接；失败返回 `415 upload_type_mismatch` / `415 asset_type_unsupported` / `400 upload_archive_rejected`，临时文件清理、最终存储键不落。工单附件复用同一套魔数与 ZIP 校验。仍不执行病毒扫描、不实际解压，未来若增加解压/扫描流程仍需独立防护。

控制台按当前租户/商品列出交付文件及 SHA-256 摘要。仅草稿版本文件可删除，删除操作先锁定版本并写入审计事件；已发布文件保持不可变。发布版本的重复请求返回原状态，不重写 `published_at`，避免改变已售权益的更新边界。上传持久化前再次锁定版本并检查草稿状态，签发凭证时在同一事务内锁定已发布版本。

下载流程：

```text
买家请求下载 → 事务锁定权益并检查有效期/额度
→ 校验文件为通用文件或权益起始版本之后的已发布版本
→ 创建 5 分钟票据并计入额度 → 记录下载开始事件
→ 从 private-assets 卷发送文件
```

兑换码 HMAC 和交付令牌哈希在数据库中全局唯一，服务端凭凭证解析租户，买家请求不传入可伪造的租户 ID。公开默认目录仍为默认空间；商户目录使用 `/spaces/{tenant_slug}`，商品效果图和 Markdown 图片 URL 通过空间路由读取。暂停租户时，兑换、交付、票据和下载入口均检查租户状态。当前是基础交付隔离，尚未启用数据库 RLS。

MVP 使用 `private-assets` Docker 卷保存文件，应用数据库只记录对象键和元数据。生产化阶段应实现 S3 适配、私有桶和签名 URL。

交付接口同时返回 `max_downloads` 与 `downloads_used`，前端据此展示额度并阻止超额下载；额度在签发票据时扣减。票据过期记录、过期权益与孤儿文件由 `cmd/maintenance` 保守清理：默认干跑，`-apply` 才删除/标记，文件仅在无数据库引用且超过 24 小时时移除。下载票据 5 分钟内可重复使用，额度按签发票据计数。

## 8. 安全边界

- MVP 运营工作台使用 bcrypt 数据库密码换取 8 小时 HMAC 会话；服务端逐请求确认账号、成员关系、租户、角色和撤销状态。公开申请的期望密码同样只保存 bcrypt 哈希，待审成员可以登录但权限集合为空。开发首次启动引导 `admin/admin`，生产版本拒绝默认凭证并需接入正式 MFA。
- 管理后台与公开兑换 API 使用不同权限中间件。租户角色新增 `member.manage` 与 `audit.read`：仅 OWNER/ADMIN 可以创建成员、调整角色/状态、查看租户审计日志；成员暂停会撤销其会话。
- 账号安全：支持修改密码（保留当前会话、撤销其他设备）、查看并撤销自己的会话；运营登录限流为 30 次/分钟/IP。
- 出站 Webhook 使用每端点独立 secret 做 HMAC-SHA256 签名（`X-NOVER-Signature: sha256=<hex HMAC(secret, timestamp + "." + body)>`）；接收端应校验时间戳与签名。v0.9.2 起保存、修改、测试与投递都会校验解析地址并拒绝私网/回环（生产）/链路本地/CGNAT，投递层 `DialContext` 复查防 DNS rebinding。
- 退款有两条入口：运营手工退款，以及外部平台签名 Webhook。两者都把兑换码标记 `REFUNDED` 并把关联权益 `REVOKED`，同时记录 `refund_source`（`MANUAL` / `WEBHOOK`）、原因与时间；Webhook 使用 `REFUND_WEBHOOK_SECRET` 做 HMAC-SHA256 验签（含 300 秒时间窗），以 `event_id` 作为幂等键，未配置密钥时端点返回 `404 refund_webhook_disabled`。
- 兑换码只保存 HMAC/哈希；密钥从环境变量或密钥管理系统注入。
- MVP 记录商品创建、文件上传、兑换码签发、凭证状态变更、退款、售后工单与下载事件；业务审计事件已绑定当前租户，并提供租户审计日志查询；Webhook 退款额外记录 `REFUND_WEBHOOK_APPLIED` 台账。
- 运营登录支持可选的 TOTP 两步验证（SHA-1/6 位/30 秒，允许 ±1 窗口）；secret 使用由 `OPERATOR_TOKEN_KEY` 派生的 AES-GCM 密钥加密存储，另生成 10 个一次性恢复码（只存 SHA-256 哈希）。登录第一步返回 5 分钟 challenge token，第二步校验 TOTP 或恢复码后才创建会话。v0.8.0 增加租户级 `require_mfa`：开启后未启用 MFA 的成员登录直接 `403 mfa_enrollment_required`，且开启动作要求操作者本人已启用 MFA（`409 mfa_required_self`）。
- 运营会话验签支持双密钥：当前 `OPERATOR_TOKEN_KEY` 失败后可回退 `OPERATOR_TOKEN_KEY_PREVIOUS`（可选，长度 ≥32），用于轮换窗口；旧密钥清空后旧会话自然失效。
- 租户隔离由服务端会话强制：所有运营查询带 `tenant_id`，跨租户行按不存在处理；v0.8.0 增加自动化负向矩阵覆盖商品/版本/文件/兑换码/权益/工单/附件/通知/下载/退款。审计导出同样只导出会话租户事件，CSV/JSON 二选一、限 5000 行。
- 成员邀请与密码重置使用一次性 token（只存哈希，72 小时/2 小时有效），由运营者线下传递链接；接受后启用账号或重置密码并撤销旧会话。系统不发送邮件。
- 每个 API 请求输出结构化访问日志（`request_id`、`method`、`path`、`route`、`status`、`duration_ms`、`ip`），响应头返回 `X-Request-Id`；健康检查不写访问日志。`/api/v1/meta` 公开版本、提交与环境信息。
- `GET /metrics` 提供 Prometheus 文本指标（请求计数、in-flight、运行时长、构建信息）；公网部署应在反向代理限制访问。
- 兑换、票据签发和上传有进程内按 IP 限流；超限返回 `429` 与 `Retry-After` 秒数。重启会清空计数，多实例需要共享限流方案。
- 下载事件记录权益、文件、结果、请求 ID 与下载追踪码（`marker`），但不记录 IP 或 User-Agent；追踪码由服务端 HMAC 派生，不包含票据 token，买家和运营可用于核对下载，不改变文件内容。
- Compose 卷持久化数据；备份与恢复流程仍待实现。
- `APP_ENV=production` 会拒绝仓库提供的示例密钥；管理员令牌、兑换 HMAC 和访问令牌密钥需分别生成并保管。

## 9. Docker Compose 边界

当前 Compose 服务：

```text
web         用户端 React 静态资源，默认 :45173（Nginx 健康检查）
console     运营端 React 静态资源，默认 :46173（Nginx 健康检查）
api         Go API，默认 :48080（/healthz 健康检查）
db          PostgreSQL，默认仅回环 :5433
maintenance 维护清理命令（Compose ops profile，按需运行）
migrate     迁移状态/应用命令（Compose ops profile，按需运行）
```

`web` 与 `console` 各自包含 Nginx 静态服务和 `/api` 反向代理。两个静态镜像独立构建；用户端镜像不包含运营页面。Compose 当前仅绑定到 loopback，不包含公网 TLS 终止。

MVP 使用 `private-assets` Docker 卷保存文件，应用数据库只记录对象键和元数据。后续可增加 Redis 和 S3/MinIO profile；所有对象数据始终保持在 Git 之外。本地存储是长期默认与唯一必需后端；S3/MinIO 仅作为可选备用适配，按需启用，不做双写、不阻塞升级。

## 10. 已实现与待实现

| 能力 | MVP 状态 |
| --- | --- |
| 商品创建与列表 | 已实现 |
| 草稿编辑、实时预览、发布/下架/归档 | 已实现 |
| 单文件私有上传和 SHA-256 | 已实现；扫描未实现 |
| 批量兑换码签发和兑换 | 已实现 |
| 可恢复的交付访问凭证 | 已实现 |
| 限额和短时下载票据 | 已实现 |
| 商品版本、版本文件与更新权限 | 已实现；发布版本必须有文件，基础版本被签发后不可撤回 |
| 数据库运营账号与可撤销会话 | 已实现；Passkey 与邮件通知待实现 |
| 商品结构化资料与公开详情接口 | 已实现（亮点/授权/技术要求/支持期/更新策略） |
| 更新策略快照与交付过滤 | 已实现（LIFETIME / TILL_DATE / CURRENT_ONLY） |
| 手工退款与权益收回 | 已实现；记录来源/原因/时间 |
| 外部退款 Webhook | 已实现（HMAC 验签、`event_id` 幂等、未知单号留痕、按订单号收权） |
| 售后工单 | 已实现（买家发起/回复，运营回复/改状态/优先级，审计留痕） |
| 工单附件与 SLA | 已实现（本地私有存储、10 MiB/类型白名单/每单 10 个、24h 首响与 72h 解决截止） |
| 运营通知中心 | 已实现（数据库触发器写入站内通知、未读数与全部已读，不外发） |
| 下载追踪与买家下载历史 | 已实现（追踪码 + 请求 ID，按租户/权益查询） |
| 权益更新提示 | 已实现（交付响应列出权益范围内更新版本） |
| 公开目录搜索与筛选 | 已实现（服务端 q/sort/update_policy，前端防抖与 URL 同步） |
| 上传内容校验 | 已实现（扩展名白名单 + 魔数 + ZIP 结构检查，防伪造扩展名与 ZIP 炸弹/穿越） |
| 孤儿附件清理 | 已实现（maintenance 扫描 `support_ticket_attachments` 引用，dry-run 默认、24h 最小年龄） |
| 审计导出 | 已实现（CSV/JSON，`audit.read`，按会话租户与时间范围） |
| 强制 MFA 与令牌轮换 | 已实现（租户 `require_mfa` + 运营令牌双密钥窗口） |
| 对象存储（S3/MinIO） | 可选备用，默认本地卷；本版本不引入对象存储依赖 |
| 成员管理、改密与会话管理 | 已实现；MFA、邀请设密、全设备策略待完善 |
| TOTP 两步验证与恢复码 | 已实现（可选启用，secret 加密存储） |
| 一次性邀请与管理员重置密码 | 已实现；邮件发送与邀请备注待补 |
| Prometheus `/metrics` | 已实现基础指标；告警与追踪待补 |
| 迁移状态 CLI 与系统状态端点 | 已实现（`nover-migrate`、`/system/status`） |
| 本地升级/回滚脚本与 Compose 健康检查 | 已实现；真实回滚演练待补 |
| 真实 PostgreSQL 集成测试与 CI | 已实现（`-tags=integration`） |
| 租户审计日志查询 | 已实现；导出与检索优化待实现 |
| 版本化数据库迁移与校验和 | 已实现；历史安装自动基线与回滚 |
| 维护清理命令（会话/票据/权益/孤儿文件） | 已实现；自动调度待接入 |
| 结构化访问日志、请求 ID 与构建信息 | 已实现 |
| CI、跨平台 QA 与一键验证 | 已实现 |
| S3 对象存储和文件扫描 | 可选备用（默认本地存储）；对象存储按需适配 |
| 凭证暂停、恢复、撤销及活动记录 | 已实现 |
| 退款与审计 | 手工退款（权益立即失效并留痕）、租户审计日志查询已实现；外部平台退款同步、审计导出与备份恢复待实现 |
