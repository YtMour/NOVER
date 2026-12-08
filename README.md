![NOVER 知屿](docs/assets/brand-banner.jpg)

# 知屿 NOVER

**A Space for Digital Discovery · 探索数字，发现更多可能**

[![version](https://img.shields.io/badge/version-0.10.13-5b7085)](CHANGELOG.md)
[![license](https://img.shields.io/badge/license-Apache--2.0-17191c)](LICENSE)
[![backend](https://img.shields.io/badge/backend-Go%201.24%20%C2%B7%20PostgreSQL%2017-a7b9cb)](server/)
[![frontend](https://img.shields.io/badge/frontend-React%2019%20%C2%B7%20TypeScript%20%C2%B7%20Vite-a7b9cb)](web/)

NOVER 是开源的**数字产品交付平台**：外部平台成交，NOVER 负责兑换凭证、购买权益、版本更新与私有文件交付。
它不做站内支付、购物车或商户分账——只把「钱已经收过之后的那一段」做可靠。

> 仓库只包含平台代码与合成数据。实际售卖的源码、素材、安装包、密钥与订单永远留在你自己的部署实例里。

---

## 它解决什么问题

```text
外部平台成交（闲鱼 / 独立站 / 私域）
        ↓  卖家签发兑换码
买家在 NOVER 打开兑换链接
        ↓  一次兑换 = 一条权益
进入专属交付空间：文件、版本、有效期、下载额度、追踪码
        ↓  有更新？权益范围内直接拿新版本
售后：工单、退款收权、审计留痕、Webhook 通知外部系统
```

![交付流程](docs/assets/delivery-flow.jpg)

| 角色 | 在 NOVER 里做什么 |
| --- | --- |
| **买家** | 打开兑换链接 → 领取文件 → 查看更新 / 下载记录 → 发起售后 |
| **商户（运营者）** | 建商品 → 传版本与文件 → 发布 → 签码 → 看兑换/下载/分析 → 处理工单与退款 |
| **平台所有者** | 审核入驻申请、分配角色权限、查看跨租户健康与审计 |
| **外部系统** | 通过 HMAC 签名的退款 Webhook 自动收权；通过出站 Webhook 接收工单与退款事件 |

---

## 界面一览

**买家侧**：公开目录、商品详情、兑换、交付空间。深色/浅色、跟随系统，移动端可用。

![买家首页](docs/assets/storefront-home.jpg)

![商品详情](docs/assets/storefront-product.jpg)

**运营控制台**（独立端口、独立构建）：数据总览与运营分析、商品发布向导、兑换码、下载追踪、工单、成员、Webhook、审计。

![控制台总览](docs/assets/console-overview.jpg)

![商品发布](docs/assets/console-products.jpg)

![出站 Webhook](docs/assets/console-webhooks.jpg)

---

## 核心能力

### 交付与权益

- **兑换码**：绑定商品与已发布起始版本；暂停 / 恢复 / 撤销 / 退款，支持批量操作与逐条跳过原因。
- **版本与文件**：SemVer 版本草稿 → 绑定文件 → 发布；已发布文件不可覆盖、不可删除。
- **权益范围**：`LIFETIME` / `TILL_DATE` / `CURRENT_ONLY` 三种更新策略在签码时快照，交付时按策略过滤版本。
- **私有下载**：5 分钟短期票据 + 每次签发计入额度 + 下载追踪码。
- **退款即收权**：手工退款或外部 Webhook 退款都会立即撤销权益并写审计。

### 买家体验

- `?code=NVR-...` 兑换链接自动预填、聚焦、滚到兑换区；兑换成功一次性横幅。
- 交付页合并提醒：7 天内到期、剩余下载 ≤2 次。
- 下载记录按结果筛选（成功/失败），追踪码可复制，支持面板内发起售后工单。
- 首页 View Transition 页面过渡、hover 预取详情、骨架屏接力、启动骨架，切换不白屏不跳位。

### 运营控制台

- ⌘/Ctrl+K 命令面板 + `#view?focus=id` 跨模块深链。
- 商品 5 步发布向导（资料 → 效果图 → 版本 → 文件 → 发布），按真实状态推进并可跳转。
- 近 7/30/90 天运营分析（兑换、下载、退款、活跃权益、Top 商品、临期码）与 CSV 导出。
- 顶部运营健康条：Webhook 死信、导出失败、工单逾期、存储超软配额一键跳转。
- 视图级懒加载 + 导航预取，控制台主包从 339KB 降到 267KB。

### 安全与治理

- 密码哈希、可撤销会话、TOTP 两步验证 + 一次性恢复码、一次性邀请与密码重置。
- RBAC 权限点（商品 / 兑换码 / 活动 / 成员 / 审计 / 工单 / Webhook / 设置）。
- 租户隔离：所有运营查询的 `tenant_id` 来自会话，从不接受前端传入。
- 上传安全：扩展名白名单、魔数校验、ZIP 结构检查、10 MiB 附件上限。
- 审计：租户审计、CSV/JSON 导出、大导出转后台任务并 24 小时过期。

### 可观测性

- `/metrics`：HTTP 计数/在途/运行时/构建信息 + Webhook 投递、审计导出、活跃权益、可兑换码、存储用量与软配额。
- `GET /ops/health`：租户内投递/导出/工单/存储聚合，控制台健康条直接消费。
- `deploy/prometheus/nover.rules.yml`：开箱可用的 9 条告警规则（API 不可用、5xx、死信、导出失败、存储超限等），说明见 [告警手册](docs/alerting.md)。

---

## 快速开始

前置：Docker 与 Docker Compose；本机开发另需 Go 1.24+、Node.js 24+。

```powershell
Copy-Item .env.example .env
docker compose up --build
```

| 入口 | 地址 |
| --- | --- |
| 买家端 | http://localhost:45173 |
| 运营控制台 | http://localhost:46173/ops-7f3c |
| Go API | http://localhost:48080 |
| PostgreSQL | 127.0.0.1:5433（仅回环） |

开发环境账号密码均为 `admin`（首次启动初始化为默认空间 `OWNER + PLATFORM_OWNER`）。
**公开部署前**必须替换 `.env` 中所有示例密钥、启用 HTTPS、开启 MFA，并配置备份。

### 本机开发

```powershell
docker compose up -d db
Get-Content .env | ForEach-Object { if ($_ -match '^([^#=]+)=(.*)$') { [Environment]::SetEnvironmentVariable($matches[1], $matches[2], 'Process') } }
$env:DATABASE_URL = "postgres://{0}:{1}@localhost:{2}/{3}?sslmode=disable" -f $env:POSTGRES_USER, $env:POSTGRES_PASSWORD, $env:DB_HOST_PORT, $env:POSTGRES_DB
$env:STORAGE_DIR = '.\runtime-data\files'
cd server; go run ./cmd/api
```

```powershell
cd web;     npm ci; npm run dev   # 45173
cd console; npm ci; npm run dev   # 46173
```

前端默认经同源 `/api` 代理访问 API，避免 `localhost` / `127.0.0.1` / 自定义域名的跨域差异；只有显式设置 `VITE_API_BASE_URL` 才直连。

---

## 常用命令

```powershell
# 一键验证：静态检查 + 单测 + 双端构建 + 业务冒烟
.\scripts\verify.ps1              # 完整
.\scripts\verify.ps1 -SkipE2E     # 快速，无需 Docker

# 五套业务冒烟（需 API 已启动）
.\scripts\qa\run-all.ps1

# 维护清理（默认 dry-run）
docker compose --profile ops run --rm maintenance
docker compose --profile ops run --rm maintenance -apply -json

# 迁移状态 / 手工应用
docker compose --profile ops run --rm migrate -status
docker compose --profile ops run --rm migrate -apply

# 升级与回滚（自动备份 + 就绪检查）
.\scripts\ops\upgrade.ps1 -DryRun
.\scripts\ops\upgrade.ps1
.\scripts\ops\upgrade.ps1 -Rollback

# 备份（数据库 dump + 私有文件卷 + manifest 校验和）
.\scripts\ops\backup.ps1 -OutputDir D:\backups\nover
```

脚本兼容 Windows PowerShell 5.1，也提供 POSIX 版 `scripts/verify.sh`。

---

## 架构

```text
web/      买家端        React 19 · TypeScript · Vite · Tailwind 4 · TanStack Query · Zod
console/  运营控制台    同栈，独立构建与端口，独立 API 客户端
server/   Go API        chi · pgx · PostgreSQL 17 · 迁移自动应用
scripts/  QA / 运维     跨平台 PowerShell（冒烟、验证、备份、升级）
docs/     产品/架构/API/运维/设计系统/审计证据
```

关键不变量（改动前请读 [AGENTS.md](AGENTS.md)）：

1. 租户来自服务端会话，绝不接受前端传入的 `tenant_id`。
2. `PUBLISHED` 版本的文件不可删除、不可覆盖；`DRAFT` 版本永不交付。
3. 兑换码绑定已发布起始版本；被引用的基础版本不可撤回。
4. 票据 5 分钟有效，每次签发计入额度。
5. 退款立即收权。
6. schema 变更只新增迁移，已应用迁移不可修改。

---

## API 摘要

完整契约（字段、错误码、分页、退避）见 [docs/api.md](docs/api.md)。

| 分组 | 代表接口 |
| --- | --- |
| 健康与元数据 | `GET /healthz`、`GET /readyz`、`GET /api/v1/meta`、`GET /metrics` |
| 公开目录 | `GET /api/v1/products`、`GET /api/v1/products/{id}`、`GET /api/v1/spaces/{slug}/products` |
| 兑换与交付 | `POST /api/v1/redeem`、`GET /api/v1/delivery`、`GET /api/v1/delivery/downloads` |
| 下载 | `POST /api/v1/assets/{id}/ticket`、`GET /api/v1/downloads/{ticket}` |
| 运营登录与安全 | `POST /cp-7f3c/login`、`/login/mfa`、`/password`、`/sessions[...]`、`/mfa[...]` |
| 商品与版本 | `/cp-7f3c/products[...]`、`/releases[...]`、`/assets[...]`、`/images[...]`、`/status` |
| 兑换码 | `POST /cp-7f3c/products/{id}/codes`、`POST /codes/{id}/action`、`POST /codes/bulk-action` |
| 运营视图 | `/activity`、`/downloads`、`/analytics?days=30`、`/ops/health`、`/system/status` |
| 工单与通知 | `/support/tickets[...]`、`/support/attachments/{id}`、`/notifications[...]` |
| 集成 | `/webhooks[...]`、`/webhooks/stats`、`/webhooks/deliveries/replay-bulk`、`POST /api/v1/integrations/refunds` |

运营接口统一使用 `Authorization: Bearer <operator-session>`；买家交付使用兑换返回的 `access_token`。错误响应为 `{"code","message"}`，逻辑判断用 `code`，展示用 `message`。

---

## 配置要点

| 变量 | 作用 |
| --- | --- |
| `OPERATOR_WEB_PATH` / `OPERATOR_API_PATH` | 控制台与运营 API 路径（默认 `/ops-7f3c`、`cp-7f3c`），改动需重建 console |
| `STORAGE_DIR` | 私有文件卷根目录（Docker 卷 `private-assets`） |
| `STORAGE_SOFT_LIMIT_BYTES` | 存储软配额，默认 0 不设限；**只告警，不阻断上传** |
| `MAX_UPLOAD_BYTES` | 单文件上传上限 |
| `REDIS_URL` | 可选；配置后限流跨实例共享，故障自动回退进程内 |
| `REFUND_WEBHOOK_SECRET` | 外部退款 Webhook 的 HMAC 密钥；未配置时接口 404 |
| `OPERATOR_TOKEN_KEY` | 运营会话签名密钥，支持双密钥轮换窗口 |

---

## 版本与路线

当前 `0.10.13`。近期交付：控制台样式与 Webhook 重做 → 三态外观与动效 → View Transition 与滚动管理 → 视图级懒加载 → 兑换闭环/发布向导/Webhook 运维 → 运营指标与分析 → 本地存储可观测 → 告警闭环与批量兑换码操作。

- 变更记录：[CHANGELOG.md](CHANGELOG.md)
- 下一阶段候选：[docs/v0.11.0-plan.md](docs/v0.11.0-plan.md)（对象存储适配、买家自助入口、质量工程）
- 迭代全景：[docs/roadmap.md](docs/roadmap.md)

**明确不在范围内**：站内支付、购物车、商户分账、多商户套餐账单、原生 App、微服务拆分。

---

## 文档索引

| 主题 | 文档 |
| --- | --- |
| 产品定位与边界 | [product-definition.md](docs/product-definition.md) |
| 技术架构与数据模型 | [architecture.md](docs/architecture.md) |
| HTTP 契约与错误码 | [api.md](docs/api.md) |
| 本地开发与排障 | [development.md](docs/development.md) |
| 部署、备份、维护 | [operations.md](docs/operations.md) |
| 升级与回滚 | [upgrade.md](docs/upgrade.md) |
| 告警与可观测性 | [alerting.md](docs/alerting.md) |
| 设计系统与可访问性 | [design-system.md](docs/design-system.md) |
| 控制台与 SaaS 设计 | [admin-saas-design.md](docs/admin-saas-design.md) |
| 智能体工作指南 | [AGENTS.md](AGENTS.md) |

审计与验收证据（按版本）：[2026-11-11](docs/audit-2026-11-11.md) · [v0.2.0](docs/audit-2026-11-19.md) · [v0.3.0](docs/audit-2026-11-19-v0.3.0.md) · [v0.4.0](docs/audit-2026-11-19-v0.4.0.md) · [v0.5.0](docs/audit-2026-11-19-v0.5.0.md) · [v0.6.0](docs/audit-2026-11-30-v0.6.0.md) · [v0.7.0](docs/audit-2026-11-30-v0.7.0.md) · [v0.8.0](docs/audit-2026-11-30-v0.8.0.md) · [v0.9.0](docs/audit-2026-11-30-v0.9.0.md) · [v0.9.1](docs/audit-2026-12-01-v0.9.1.md) · [v0.9.2](docs/audit-2026-12-01-v0.9.2.md) · [v0.10.x 累积审计](docs/audit-2026-12-01-v0.10.0.md)

---

## 视觉与许可

“极简岛屿 / Minimal Island”：暖白 `#F6F6F3` 主背景、墨黑 `#17191C` 文字、雾蓝 `#A7B9CB` 装饰、银灰 `#D9DDE2` 边界、深雾蓝 `#5B7085` 操作色。字体使用系统/开源字体栈，不打包商业字体；动效可关闭（`prefers-reduced-motion`），兑换与下载永远可用。

仓库以 **Apache License 2.0** 发布；售卖文件与运行数据不属于本仓库，也不随开源代码分发。

---

<p align="center"><sub>知屿 NOVER · 一次购买，获得清晰、可追踪的数字交付。</sub></p>
