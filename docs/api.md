# API 接口说明

面向客户端、集成方与 AI 智能体的 HTTP 契约。所有接口使用 JSON，错误统一返回：

```json
{ "code": "invalid_json", "message": "Enter a valid username and password." }
```

响应头包含 `X-Request-Id`，可用于对照 API 访问日志。限流响应返回 `429` 与 `Retry-After`（秒）。

## 1. 基础信息

| 项 | 值 |
| --- | --- |
| Base URL（本地） | `http://127.0.0.1:48080` |
| 公开 API 前缀 | `/api/v1` |
| 运营 API 前缀 | `/api/v1/cp-7f3c`（由 `OPERATOR_API_PATH` 配置） |
| 运营认证 | `Authorization: Bearer <operator-session>`（8 小时，可服务端撤销） |
| 买家交付认证 | `Authorization: Bearer <access_token>`（兑换返回，有效期由兑换码决定） |
| 健康检查 | `GET /healthz`、`GET /readyz`、`GET /api/v1/meta` |
| 内容类型 | `application/json; charset=utf-8`（下载为文件流） |

## 2. 构建与健康

### `GET /api/v1/meta`

公开，无敏感信息，用于确认服务版本。

```json
{
  "name": "nover",
  "version": "0.5.0",
  "commit": "8d75a0f",
  "built_at": "2026-11-19T05:00:00Z",
  "environment": "development",
  "schema_version": "0004"
}
```

### `GET /readyz`

数据库可用时返回 `{"status":"ready"}`，否则 `503 database_unavailable`。配置 `REDIS_URL` 时额外返回 `redis: "ok" | "unavailable"`；Redis 不可用不会让就绪检查失败（v0.9.0）。

### `GET /metrics`

Prometheus 文本格式（`text/plain; version=0.0.4`），包含：

- `nover_http_requests_total{method,route,status}`：按 chi 路由模式聚合的请求计数；
- `nover_http_requests_in_flight`：当前处理中的请求数；
- `nover_uptime_seconds`：进程运行时间；
- `nover_build_info{version,commit}`：构建身份。

`/metrics` 为公开端点，适合内网抓取；公网部署应在反向代理层限制访问。

## 3. 公开商品与申请

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/v1/products` | 默认空间公开商品目录 |
| `GET` | `/api/v1/products/{productID}` | 默认空间公开商品详情（仅 `ACTIVE`） |
| `GET` | `/api/v1/spaces/{slug}/products` | 指定商户空间目录；返回 `space_name` |
| `GET` | `/api/v1/spaces/{slug}/products/{productID}` | 指定商户空间商品详情 |
| `GET` | `/api/v1/products/{productID}/images/{imageID}` | 默认空间商品效果图 |
| `GET` | `/api/v1/spaces/{slug}/products/{productID}/images/{imageID}` | 商户空间效果图 |
| `GET` | `/sitemap.xml` · `/robots.txt` | 站点地图与爬虫规则（v0.10.16） |
| `GET` | `/seo/product/{id}` · `/seo/spaces/{slug}/product/{id}` · `/seo/site` | 标题/描述/canonical/og_image/JSON-LD（v0.10.16） |
| `POST` | `/api/v1/join-applications` | 提交加入申请，返回 `{id,status,created_at}` |
| `POST` | `/api/v1/invitations/accept` | 使用一次性邀请/重置 token 设置密码（无需登录） |

目录响应包含商品名称、简介、Markdown 详情、状态、当前发布版本、更新说明、文件数量与效果图列表；不包含交付文件和下载地址。效果图按 `sort_order` 排序（v0.10.14），运营在控制台调整顺序后公开详情页与目录立即生效。

SEO 输出（v0.10.16）：

- 绝对地址来自 `PUBLIC_BASE_URL`（缺省回落 `STOREFRONT_URL`，再回落请求 Host）；默认 Compose 指向买家端 `:45173`。
- `/seo/*` 响应字段：`title`（≤60 字符）、`description`（≤155 字符，按字符截断）、`canonical`、`og_image`、`json_ld`（`Product` + `BreadcrumbList`，不含价格）。
- 只有 `ACTIVE` 商品有 SEO 输出，其余 `404 product_not_found`；`/robots.txt` 禁止 `/ops-*`、`/api/`、`/metrics` 等运营路径。

商品资料字段（列表与详情一致）：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `highlights` | `string[]` | 亮点，最多 8 条，每条 ≤120 字符 |
| `license_terms` | `string` | 授权/商用说明，≤2000 字符 |
| `requirements` | `string` | 技术要求，≤2000 字符 |
| `support_period` | `string` | 支持期说明，≤120 字符 |
| `update_policy` | `LIFETIME` / `TILL_DATE` / `CURRENT_ONLY` | 更新策略 |
| `update_until` | `string \| null` | 仅 `TILL_DATE` 时存在，RFC3339 时间 |

详情不存在、已下架或租户空间不可用时返回 `404 product_not_found` / `space_not_found`。

目录列表（`GET /api/v1/products` 与 `GET /api/v1/spaces/{slug}/products`）支持查询参数：

| 参数 | 取值 | 说明 |
| --- | --- | --- |
| `q` | 1–60 字符 | 匹配商品名称与短描述，`%`、`_`、`\` 按字面转义 |
| `sort` | `latest`（默认）/ `name` | 最新按 `published_at DESC NULLS LAST, created_at DESC`；名称按 `name ASC` |
| `update_policy` | `LIFETIME` / `TILL_DATE` / `CURRENT_ONLY` | 精确过滤 |

非法 `q` 长度、`sort` 或 `update_policy` 返回 `400 invalid_product_filter`；响应仍为商品数组，不分页。

## 4. 兑换与交付

### `POST /api/v1/redeem`

```json
{ "code": "NVR-XXXX-XXXX-XXXX-XXXX-XXXX-XX" }
```

成功 `201`（重复兑换返回 `200` 并恢复同一凭证）：

```json
{ "access_token": "...", "product_id": "..." }
```

常见错误：`invalid_code_format`、`code_not_found`、`code_unavailable`、`code_expired`、`rate_limited`。

### `POST /api/v1/redeem/lookup`

买家找回入口：只看状态、不消耗兑换次数（v0.10.14）。请求体同 `redeem`，限流按 IP 30 次/分钟。

```json
// 未兑换
{ "status": "ASSIGNED", "product_name": "...", "code_ttl_until": "...", "access_days": 30, "max_downloads": 5 }

// 权益生效中：同时重新签发交付门票
{ "status": "ACTIVE", "product_name": "...", "access_token": "...", "valid_until": "...", "max_downloads": 5, "downloads_used": 0 }

// 失效
{ "status": "REVOKED", "product_name": "...", "hint": "code_revoked" }
```

- 状态集合：`ASSIGNED`、`ACTIVE`、`SUSPENDED`、`REVOKED`、`REFUNDED`、`EXPIRED`；只有 `ACTIVE` 返回 `access_token`。
- **`ACTIVE` 会轮换门票**：服务端写入新的 `access_token_hash`，此前分发的旧链接立即失效。这是“找回”的代价，也是泄露链接的止损手段。
- 不返回订单号、租户或其他买家数据；错误与 `redeem` 一致（`invalid_code_format` / `code_not_found` / `rate_limited`）。

### `GET /api/v1/delivery`

请求头：`Authorization: Bearer <access_token>`。

```json
{
  "entitlement_id": "...",
  "valid_until": "2026-12-19T04:00:00Z",
  "max_downloads": 10,
  "downloads_used": 2,
  "update_policy": "TILL_DATE",
  "update_until": "2027-01-31T00:00:00Z",
  "base_version": "1.0.0",
  "product": { "id": "...", "name": "...", "description": "...", "detail": "...", "status": "ACTIVE" },
  "assets": [
    {
      "id": "...",
      "product_id": "...",
      "release_id": "...",
      "release_version": "1.0.0",
      "file_name": "source.zip",
      "mime_type": "application/zip",
      "size_bytes": 123456,
      "sha256": "..."
    }
  ],
  "updates": [
    { "release_id": "...", "version": "1.1.0", "changelog": "修复若干问题", "published_at": "..." }
  ]
}
```

只返回通用文件、权益起始版本及其之后满足更新策略的已发布版本；草稿版本永不出现在交付中。`updates` 列出权益范围内、晚于起始版本的已发布版本（按发布时间倒序），没有时为空数组，不会省略字段。

更新策略在兑换码签发时从商品快照，兑换后复制到权益：

- `LIFETIME`：起始版本 + 之后所有已发布版本；
- `TILL_DATE`：额外包含 `published_at <= update_until` 的已发布版本；
- `CURRENT_ONLY`：仅起始版本（以及历史通用文件）。

起始版本与实际发布文件不受策略影响，始终可见。

### `POST /api/v1/assets/{assetID}/ticket`

请求头同上。成功 `201`：

```json
{ "url": "/api/v1/downloads/<short-lived-token>", "marker": "NV3f9a2c1b0d4e5f6a7b8c", "expires_at": "..." }
```

票据默认 5 分钟；每次签发计入权益的下载额度。`marker` 是买家侧可见的下载追踪码（`NV` + 20 位十六进制），由服务端从权益、文件与票据派生，不包含票据 token，也不可反推。错误：`delivery_auth_invalid`、`entitlement_expired`、`download_limit_reached`、`asset_not_found`。

### `GET /api/v1/downloads/{token}`

返回文件流（`Content-Disposition: attachment`），成功响应头带 `X-Download-Marker`（与票据 `marker` 一致）。票据过期或权益失效返回 `410 download_link_expired`。

### `GET /api/v1/delivery/downloads`

请求头同上。返回该权益最近的下载记录（`limit` 1–50，默认 20）：

```json
{
  "items": [
    {
      "id": "...",
      "marker": "NV3f9a2c1b0d4e5f6a7b8c",
      "file_name": "source.zip",
      "release_version": "1.0.0",
      "result": "STARTED",
      "created_at": "..."
    }
  ],
  "total": 1
}
```

`result` 为 `STARTED`（已开始下载）或 `FAILED`（文件读取失败等）。只返回当前凭证对应的权益；参数非法返回 `400 invalid_pagination`，凭证无效返回 `401 delivery_auth_required` / `delivery_auth_invalid`。

### 外部退款 Webhook

`POST /api/v1/integrations/refunds`（公开，无运营会话；需要配置 `REFUND_WEBHOOK_SECRET`）

外部平台（实际收款方）在退款后调用该端点，NOVER 按外部订单号自动收权：

```text
X-Nover-Signature: t=<unix 秒>,v1=<hex>
X-Nover-Event-Id: <event_id>
```

签名 = `hex(HMAC-SHA256(secret, "<t>" + "." + <原始请求体>))`，常量时间比较；时间戳与当前时间相差超过 300 秒拒绝。请求体：

```json
{
  "event_id": "evt_...",
  "type": "order.refunded",
  "order_ref": "ORDER-123",
  "tenant_slug": "optional",
  "reason": "optional, <=300 字符"
}
```

响应：

| 状态 | 响应 | 含义 |
| --- | --- | --- |
| `202` | `{"status":"applied","refunded_codes":2}` | 已按 `external_order_ref` 收权 |
| `202` | `{"status":"ignored","refunded_codes":0}` | 重复投递已记录、无匹配单号或未知 `tenant_slug` |
| `200` | `{"status":"duplicate"}` | 同一 `event_id` 重放，未改任何数据 |

错误码：`invalid_webhook_payload`（400）、`invalid_signature` / `webhook_timestamp_invalid`（401）、`refund_webhook_disabled`（404，未配置 secret）、`rate_limited`（429，60 次/分钟/IP）。

收权语义与手工退款一致：兑换码置 `REFUNDED`，写入 `refund_source='WEBHOOK'`、`refund_reason`、`refunded_at`，关联权益置 `REVOKED`，并写租户审计 `REFUND_WEBHOOK_APPLIED`。幂等由 `refund_webhook_events.event_id` 唯一约束保证；租户从不来自客户端授权，`tenant_slug` 只用于收窄匹配。手工退款写入 `refund_source='MANUAL'`。

## 5. 运营控制台 API

所有接口需要运营会话，并受权限点控制。租户来自会话，不接受客户端传入 `tenant_id`。

### 5.1 会话与身份

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `POST` | `/api/v1/cp-7f3c/login` | 公开（限流） | 用户名密码换会话；启用 MFA 时返回两步挑战 |
| `POST` | `/api/v1/cp-7f3c/login/mfa` | 公开（限流） | 使用 challenge_token + TOTP/恢复码完成登录 |
| `GET` | `/api/v1/cp-7f3c/session` | 登录 | 当前账号、租户、角色、权限点 |
| `POST` | `/api/v1/cp-7f3c/session/revoke` | 登录 | 服务端撤销当前会话 |
| `GET` | `/api/v1/cp-7f3c/mfa` | 登录 | MFA 状态与剩余恢复码 |
| `POST` | `/api/v1/cp-7f3c/mfa/setup` | 登录 | 生成 TOTP secret、otpauth URI、10 个恢复码 |
| `POST` | `/api/v1/cp-7f3c/mfa/enable` | 登录 | 用验证码启用 MFA |
| `POST` | `/api/v1/cp-7f3c/mfa/disable` | 登录 | 密码 + 验证码/恢复码关闭 MFA |

```bash
curl -s -X POST http://127.0.0.1:48080/api/v1/cp-7f3c/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"admin"}'
```

启用 MFA 后，登录分为两步：

```json
// 第一步响应
{ "mfa_required": true, "challenge_token": "...", "expires_at": "..." }
```

```bash
curl -s -X POST http://127.0.0.1:48080/api/v1/cp-7f3c/login/mfa \
  -H 'Content-Type: application/json' \
  -d '{"challenge_token":"...","code":"123456"}'
```

第二步接受 6 位 TOTP 或一次性恢复码（可含连字符），成功响应与普通登录一致。挑战 5 分钟有效；错误码 `invalid_mfa_code`、`mfa_challenge_invalid`。MFA 设置时返回 `otpauth_url` 与 10 个恢复码（仅本次展示），验证码验证通过后才正式启用。

### 5.2 商品、版本与文件

| 方法 | 路径 | 权限 |
| --- | --- | --- |
| `GET` | `/products` | `product.read` |
| `POST` | `/products` | `product.write` |
| `PUT` | `/products/{id}` | `product.write` |
| `POST` | `/products/{id}/status` | `product.publish` |
| `GET/POST` | `/products/{id}/images[...]` | `product.read` / `product.write` |
| `PUT` | `/products/{id}/images/order` | `product.write`（完整排列，写审计） |
| `PATCH` | `/products/{id}/images/{imageID}` | `product.write`（`alt_text`，≤240 字符） |
| `GET` | `/products/{id}/releases` | `product.read` |
| `POST` | `/products/{id}/releases` | `product.write` |
| `POST` | `/products/{id}/releases/{releaseID}/status` | `product.publish` |
| `GET` | `/products/{id}/assets` | `product.read` |
| `POST` | `/products/{id}/assets`（multipart：`file`、`release_id`） | `fulfillment.write` |
| `DELETE` | `/products/{id}/assets/{assetID}` | `fulfillment.write`（仅草稿版本） |

`POST /products` 与 `PUT /products/{id}` 除名称、简介、Markdown 详情外，还接收 `highlights`（string[]）、`license_terms`、`requirements`、`support_period`、`update_policy`、`update_until`。`TILL_DATE` 必须同时提供 `update_until`；其他策略的 `update_until` 必须为 `null`。

规则：

- 商品切换为 `ACTIVE` 前必须至少有一个交付文件；
- 版本发布要求商品为 `ACTIVE` 且该版本至少有一个文件；
- 已发布文件不可删除；被兑换码引用的版本不可撤回（`release_in_use`）。
- 交付文件上传（v0.8.0）按扩展名白名单校验并核对文件魔数，ZIP 家族（zip/apk/ipa/whl/epub）额外检查中央目录：条目 ≤1000、单条目解压 ≤512 MiB、总量 ≤1 GiB、压缩比上限，拒绝绝对路径、`..`、反斜杠、盘符与符号链接。未知扩展名 → `415 asset_type_unsupported`；魔数不符 → `415 upload_type_mismatch`；ZIP 不安全 → `400 upload_archive_rejected`。允许的扩展名：png/jpg/jpeg/webp/gif、pdf/txt/md/csv/json/epub、zip/apk/ipa/whl/7z/rar/gz/tar、exe/msi/dmg/pkg、ps1/sh/bat/cmd。

### 5.3 兑换码与活动

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `POST` | `/products/{id}/codes` | `code.issue` | 批量签发，明文仅本次响应返回；同时快照商品更新策略 |
| `POST` | `/codes/{codeID}/action` | `code.manage` | `SUSPEND` / `RESUME` / `REVOKE` / `REFUND`（可带 `reason`） |
| `POST` | `/codes/bulk-action` | `code.manage` | 批量动作（1–100 条），返回 `updated` 与逐条 `skipped` |
| `GET` | `/activity` | `activity.read` | 最近兑换与下载活动，含退款来源 |
| `GET` | `/downloads?marker=&entitlement_id=&limit=&offset=` | `activity.read` | 租户内下载事件追踪（按追踪码/权益精确匹配） |

退款：`{"action":"REFUND","reason":"可选，≤300 字符"}`。成功返回 `{"status":"REFUNDED"}`，关联权益转为 `REVOKED`；已退款/已撤销/已过期返回 `409 code_not_refundable`。退款动作与原因写入审计事件，兑换码同时记录 `refund_source='MANUAL'`、`refund_reason` 与 `refunded_at`；外部 Webhook 退款记录 `refund_source='WEBHOOK'`。

批量动作（v0.10.13）：

```text
POST /api/v1/cp-7f3c/codes/bulk-action
{"code_ids":["<id>", "..."], "action":"SUSPEND", "reason":"可选，仅 REFUND"}
→ {"updated":2,"skipped":[{"code_id":"...","code":"QV4Y","code_status":"REDEEMED","reason":"This code already has that status."}]}
```

- 1–100 个 `code_ids`，越界返回 `400 invalid_code_ids`；动作集合与单条一致。
- 只处理本租户的兑换码；不满足状态机的条目进入 `skipped` 并附原因，不中断整批。
- `code` 为脱敏后缀（明文只存 HMAC，无法回显）；实际变更写审计。

`GET /activity` 支持分页，条目同时返回 `refund_source`、`refund_reason`、`refunded_at`。

`GET /downloads` 的 `marker` 为买家交付页展示的追踪码（大小写与空格会自动归一化），`entitlement_id` 为权益 ID；两者都是精确匹配，最多 64 字符。响应：

```json
{
  "items": [
    {
      "id": "...", "marker": "NV3f9a2c1b0d4e5f6a7b8c", "file_name": "source.zip",
      "release_version": "1.0.0", "result": "STARTED", "created_at": "...",
      "entitlement_id": "...", "asset_id": "...", "request_id": "..."
    }
  ],
  "total": 1,
  "limit": 50,
  "offset": 0,
  "has_more": false
}
```

过滤值超长返回 `400 invalid_download_filter`；分页非法返回 `400 invalid_pagination`。

`GET /activity` 支持分页：

```text
?limit=50&offset=0    # limit 1-200，默认 100；offset >= 0
```

```json
{
  "items": [],
  "summary": { "total_codes": 0, "redeemed_codes": 0, "download_events": 0, "products": [] },
  "total": 0,
  "limit": 100,
  "offset": 0,
  "has_more": false
}
```

非法分页参数返回 `400 invalid_pagination`。

### 5.4 组织与系统

| 方法 | 路径 | 权限 |
| --- | --- | --- |
| `GET` | `/applications` | `application.read` |
| `POST` | `/applications/{id}/review` | `application.review` |
| `GET` | `/members` | `member.read` |
| `POST` | `/members` | `member.manage` |
| `PATCH` | `/members/{membershipID}` | `member.manage` |
| `GET` | `/members/invitations` | `member.manage` |
| `POST` | `/members/invitations` | `member.manage` |
| `POST` | `/members/invitations/{id}/revoke` | `member.manage` |
| `POST` | `/members/{membershipID}/password-reset` | `member.manage` |
| `GET/PUT` | `/settings` | `settings.read` / `settings.manage` |
| `GET` | `/sessions` | 登录即可 |
| `POST` | `/sessions/{id}/revoke` | 登录即可（仅自己的会话） |
| `POST` | `/sessions/revoke-others` | 登录即可 |
| `POST` | `/password` | 登录即可 |
| `GET` | `/audit-events` | `audit.read` |
| `GET` | `/audit-events/export` | `audit.read` |
| `GET` | `/audit-exports` | `audit.read` |
| `POST` | `/audit-exports` | `audit.read` |
| `GET` | `/audit-exports/{id}` | `audit.read` |
| `DELETE` | `/audit-exports/{id}` | `audit.read`（仅取消 `PENDING`） |
| `GET` | `/audit-exports/{id}/download` | `audit.read` |
| `GET/PUT` | `/security` | `settings.read` / `settings.manage` |
| `GET/POST` | `/webhooks` | `webhook.read` / `webhook.manage` |
| `PUT/DELETE` | `/webhooks/{id}` | `webhook.manage` |
| `POST` | `/webhooks/{id}/rotate-secret` | `webhook.manage` |
| `POST` | `/webhooks/{id}/test` | `webhook.manage` |
| `GET` | `/webhooks/deliveries` | `webhook.read` |
| `GET` | `/webhooks/stats` | `webhook.read` |
| `POST` | `/webhooks/deliveries/replay-bulk` | `webhook.manage` |
| `POST` | `/webhooks/deliveries/{id}/replay` | `webhook.manage` |
| `GET` | `/system/status` | `settings.read` |
| `GET` | `/ops/health` | `activity.read` |
| `GET` | `/analytics?days=7\|30\|90` | `activity.read` |

审核动作：`REVIEW`、`APPROVE`、`REJECT`。重复审核已完成状态返回 `409 application_status_conflict`；审核通过激活独立租户 OWNER。

成员管理：

- 推荐使用一次性邀请：`POST /members/invitations` 请求 `{username, display_name, role}`，返回一次性 `token` 与 `expires_at`；运营者把 `${console_url}${operator_web_path}/accept?token=...` 链接线下发给成员，成员在公开接口 `POST /api/v1/invitations/accept`（`{token, password}`）设置密码后账号激活。
- `GET /members/invitations` 返回邀请状态（`PENDING` / `USED` / `EXPIRED` / `REVOKED`）；可对未使用邀请执行撤销。
- `POST /members/{membershipID}/password-reset` 为现有成员生成 2 小时有效的一次性重置链接；使用后撤销该成员全部会话。
- 兼容接口 `POST /members` 仍可用运营者指定初始密码直接创建成员；生产推荐邀请流程。
- `PATCH /members/{membershipID}` 请求 `{role?, status?}`；不能修改自己（`member_self_forbidden`）或 OWNER（`member_owner_protected`）；暂停成员会撤销其会话。
- 账号邀请/重置 token 只保存哈希，一次性使用；系统不发送邮件，链接由运营者线下传递。

账户安全：

- `POST /password` 请求 `{current_password, new_password}`；成功后当前会话保留，其他设备会话失效。
- `GET /sessions` 返回当前账号的有效会话；可单个撤销或一次性撤销其他设备。

审计日志：

```text
GET /audit-events?limit=50&offset=0&action=REFUND&resource_type=redeem_code&resource_id=<id>
```

- `resource_id`（v0.10.0）为精确匹配，最长 128 字符，用于控制台跨模块深链（商品、工单、Webhook 端点等）；超长返回 `400 invalid_audit_filter`。

```json
{
  "items": [
    {
      "id": "...",
      "actor": "admin",
      "action": "REFUND",
      "resource_type": "redeem_code",
      "resource_id": "...",
      "metadata": { "status": "REFUNDED", "reason": "..." },
      "created_at": "..."
    }
  ],
  "total": 1,
  "limit": 50,
  "offset": 0,
  "has_more": false
}
```

审计导出（v0.8.0）：

```text
GET /audit-events/export?format=csv|json&from=2026-11-01T00:00:00Z&to=2026-11-30T23:59:59Z&limit=1000
```

- `format` 默认 `csv`；`limit` 默认 1000、最大 5000；`from`/`to` 为 RFC3339，非法或 `from > to` 返回 `400 invalid_audit_export`。
- 只导出当前会话租户的事件，按 `created_at DESC`，最多 5000 条。
- CSV：`text/csv; charset=utf-8`，表头 `created_at,actor,action,resource_type,resource_id,metadata_json`，`Content-Disposition: attachment; filename="audit-events-YYYYMMDD.csv"`，值由 `encoding/csv` 转义。
- JSON：`{items:[...], total, from, to}`，`from`/`to` 为归一化到 UTC 的 RFC3339 或 `null`。

空间安全设置（v0.8.0）：

```text
GET /api/v1/cp-7f3c/security        → {"require_mfa":false,"mfa_enabled":false}
PUT /api/v1/cp-7f3c/security        {"require_mfa":true}
```

- 开启 `require_mfa` 后，未启用 MFA 的成员登录返回 `403 mfa_enrollment_required`，不创建会话；已启用 MFA 的成员仍走两步挑战。
- 当前操作者自己未启用 MFA 时开启返回 `409 mfa_required_self`；缺字段返回 `400 invalid_security_settings`。
- 修改写入租户审计 `TENANT_SECURITY_UPDATED`（`resource_type='tenant'`，metadata 含 `require_mfa`）。

异步审计导出（v0.9.0，超过同步上限时使用）：

```text
POST /api/v1/cp-7f3c/audit-exports   {"format":"csv","from":"2026-11-01T00:00:00Z","to":"2026-11-30T23:59:59Z"}
→ 202 {"id":"...","status":"PENDING"}
GET  /api/v1/cp-7f3c/audit-exports?limit=10
→ {"items":[{"id","status","attempts","last_error","created_at","result":{...}|null}],"limit":10}
GET  /api/v1/cp-7f3c/audit-exports/{id}
→ {"id","status","attempts","last_error","created_at","result":{"rows","size_bytes","format","expires_at","download_url"}|null}
DELETE /api/v1/cp-7f3c/audit-exports/{id}   → 200 {"status":"FAILED","cancelled":true}
GET  /api/v1/cp-7f3c/audit-exports/{id}/download
```

- 状态 `PENDING → RUNNING → DONE | FAILED`；`download_url` 仅在 `DONE` 且未过期（24 小时）时出现。
- `DELETE /audit-exports/{id}`（v0.10.0）只取消 `PENDING` 任务，置 `FAILED` 且 `last_error='cancelled by operator'`；`RUNNING` 或已结束任务返回 `409 export_not_cancellable`，不存在返回 `404 export_not_found`。
- `GET /audit-exports?limit=` 返回当前租户最近任务（默认 10，最大 50），用于刷新页面后继续下载；`limit` 非法返回 `400 invalid_pagination`。
- 每租户最多 3 个 `PENDING/RUNNING` 任务，超出返回 `409 export_limit_reached`。
- 下载与同步导出的 CSV/JSON 语义一致，文件名 `audit-events-YYYYMMDD.csv|json`；过期、跨租户或不存在统一 `404 export_not_found`。
- 任务由 API 进程内 worker 执行（`FOR UPDATE SKIP LOCKED`，单条领取，失败按 30s/1m/2m 退避，最多 3 次）；`RUNNING` 超过 15 分钟视为崩溃并被重新领取。
- 参数非法 `400 invalid_audit_export`，请求体非法 `400 invalid_json`；单任务上限 200000 行，超限任务置 `FAILED` 并提示缩小时间范围。结果 JSON 损坏时状态接口返回 `FAILED` + `last_error`，不返回 500。

出站 Webhook（v0.9.0）：

```text
POST /api/v1/cp-7f3c/webhooks
{"name":"billing","url":"https://hooks.example.com/nover","events":["refund.applied"],"enabled":true,"description":""}
→ 201 {"webhook":{...},"secret":"<64 hex，仅此一次>"}
```

- 事件白名单：`refund.applied`、`ticket.created`、`ticket.replied`；地址必须 `https`（`development` 环境允许 `http://localhost` / `127.0.0.1`）；每租户最多 10 个端点。
- **目标地址校验（v0.9.2）**：保存、修改、测试与投递都会解析主机名并拒绝私网/回环（生产）/链路本地/CGNAT/未指定地址（生产环境额外拒绝 benchmark 地址）；投递时在 `DialContext` 复查解析结果，防 DNS rebinding。开发与测试环境允许回环与 198.18.0.0/15 本地代理 fake-ip 段以便本地接收器，生产环境禁止。
- `PUT /webhooks/{id}` 全量更新；置 `enabled=false` 会同时把该端点 `PENDING` 投递置 `FAILED`（`last_error=endpoint disabled`），dispatcher 只领取启用端点。`POST /webhooks/{id}/rotate-secret` 轮换并一次性返回新 secret，同时把 `PENDING` 投递置 `FAILED`（`secret rotated; replay after updating the receiver`），更新接收端后再重放；`POST /webhooks/{id}/test` 同步测试并返回 `{ok,status_code,error?}`，非 2xx 时 `error` 为 `HTTP <code>`。
- **软删除（v0.10.0）**：`DELETE /webhooks/{id}` 将端点标记 `deleted_at` 并禁用，不再出现在列表、不参与投递；其历史投递保留（列表仍显示端点名），排队中的 `PENDING` 投递置 `FAILED`（`last_error=endpoint deleted`）。对已删除端点重放返回 `409 webhook_disabled`，再次删除返回 `404 webhook_not_found`。
- 投递请求头：`X-NOVER-Timestamp`、`X-NOVER-Event`、`X-NOVER-Delivery`、`X-NOVER-Signature: sha256=<hex HMAC-SHA256(secret, timestamp + "." + body)>`；body 为 `{id,event,created_at,data}`。
- 失败重试 30s/2m/10m/1h/6h，第 5 次进入 `DEAD`；`POST /webhooks/deliveries/{id}/replay` 仅接受 `FAILED`/`DEAD`，重放后 `attempts=0`。dispatcher 以 `locked_at/locked_by` 租约（10 分钟）领取，多实例不会重复投递。
- `GET /webhooks/stats`（v0.10.10）返回最近 24h 的 `{window_hours,endpoints[{endpoint_id,name,url,enabled,total,delivered,failed,dead,pending,success_rate}]}`；窗口固定，租户来自会话，零投递端点也会出现。
- `POST /webhooks/deliveries/replay-bulk`（v0.10.10）body `{endpoint_id?, status?}`，`status` 仅 `FAILED`/`DEAD`（省略=两类都重放）；只处理启用且未删除端点，返回 `{replayed:n}` 并写审计 `WEBHOOK_DELIVERIES_REPLAYED`。非法状态返回 `400 invalid_webhook`，端点不存在返回 `404 webhook_not_found`，端点停用返回 `409 webhook_disabled`。
- 错误码：`invalid_webhook`(400，含非法 URL/事件/状态)、`webhook_not_found`(404)、`webhook_limit_reached`(409)、`webhook_disabled`(409，向已停用/已删除端点重放)。
- 新增权限 `webhook.read` / `webhook.manage`（租户 OWNER/ADMIN 与平台所有者）。

系统状态（升级/运维观测）：

```text
GET /api/v1/cp-7f3c/system/status
```

```json
{
  "app": {
    "name": "nover",
    "version": "0.5.0",
    "commit": "unknown",
    "built_at": "unknown",
    "environment": "development",
    "uptime_seconds": 123
  },
  "database": {
    "ready": true,
    "latency_ms": 1.8,
    "migrations": { "applied": 4, "pending": 0, "latest": "0004" },
    "schema_ready": true
  },
  "storage": { "path": "/var/lib/nover/files", "writable": true }
}
```

`pending > 0` 表示需要执行迁移（`nover-migrate -apply` 或重启 API）。迁移 CLI 与升级流程见[升级指南](upgrade.md)。

运营健康聚合（v0.10.0）：

```text
GET /api/v1/cp-7f3c/ops/health
→ {
  "generated_at": "2026-12-01T03:00:00Z",
  "failed_webhooks": 1, "dead_webhooks": 0, "pending_webhooks": 2,
  "failed_exports": 1, "active_exports": 1,
  "open_tickets": 3, "overdue_tickets": 1, "unresponded_first": 1,
  "storage_used_bytes": 173, "storage_soft_limit_bytes": 0,
  "storage_usage_ratio": 0, "storage_over_soft_limit": false, "storage_error": false
}
```

- 权限 `activity.read`；所有计数按运营会话 `tenant_id` 聚合，无跨租户数据。
- `failed_webhooks`/`dead_webhooks`/`pending_webhooks` 来自投递表；`failed_exports`/`active_exports` 指异步审计导出（`FAILED` / `PENDING+RUNNING`）。
- `overdue_tickets` 为 `OPEN/PENDING` 且已过 `resolve_due`；`unresponded_first` 为 `OPEN` 且未首次响应并已过 `first_response_due`。
- 存储字段（v0.10.13）口径与 `/system/status` 一致：交付文件 + 工单附件，跨租户；`storage_error=true` 表示用量读不到（字节为 0，其他计数不受影响）。

运营分析（v0.10.11）：

```text
GET /api/v1/cp-7f3c/analytics?days=30
→ {
  "window_days": 30, "generated_at": "...",
  "totals": {"redemptions":5,"downloads":1,"refunds":0,"active_entitlements":3},
  "daily": [{"date":"2026-11-02","redemptions":0,"downloads":0}, ...],
  "top_products": [{"product_id":"...","name":"...","redemptions":3,"downloads":1}],
  "expiring_codes": 0, "expiring_within_days": 7
}
```

- `days` 仅接受 `7` / `30` / `90`，其他值 `400 invalid_window_days`；每日按 UTC 自然日分桶并补零。
- 租户只来自运营会话；下载只统计 `download_events.result='STARTED'`，活跃权益为 `ACTIVE` 且未过期。

系统状态存储块（v0.10.12）：

```text
GET /api/v1/cp-7f3c/system/status → storage: {
  "path": "/var/lib/nover/files", "writable": true,
  "used_bytes": 173, "asset_bytes": 173, "attachment_bytes": 0,
  "soft_limit_bytes": 0, "usage_ratio": 0, "over_soft_limit": false
}
```

- 用量跨租户汇总 `assets` 与 `support_ticket_attachments`；审计导出产物不计入。
- `soft_limit_bytes=0` 表示未配置：`usage_ratio` 固定 0、`over_soft_limit` 恒为 false。
- 软配额只做观测，上传接口不会因超限被拒绝。聚合失败时字节为 0 并额外返回 `storage_error`。

### 5.5 售后工单

买家在交付页使用 `Authorization: Bearer <access_token>` 直接发起工单；租户、商品与权益全部由凭证推导，客户端不能指定。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/api/v1/support/tickets` | `{category, subject, message}`；`category` 为 `DOWNLOAD` / `LICENSE` / `REFUND` / `OTHER`；主题 1–120 字符、正文 1–4000 字符；限流 5 次/小时/凭证 |
| `GET` | `/api/v1/support/tickets` | 当前权益的工单列表（最多 20 条，按最近活动排序） |
| `GET` | `/api/v1/support/tickets/{ticketID}` | `{ticket, messages}`；跨权益/跨租户统一 `404 ticket_not_found` |
| `POST` | `/api/v1/support/tickets/{ticketID}/messages` | `{message}`；已解决工单会被重新打开为 `OPEN`，已关闭工单返回 `409 ticket_closed`；限流 20 次/小时/凭证 |

运营侧：

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/support/tickets?status=&limit=&offset=` | `support.read` | 租户工单分页 + `counts`（OPEN/PENDING/RESOLVED/CLOSED） |
| `GET` | `/support/tickets/{ticketID}` | `support.read` | 工单详情与消息时间线 |
| `POST` | `/support/tickets/{ticketID}/messages` | `support.manage` | 运营回复；`OPEN` 自动转为 `PENDING` |
| `PATCH` | `/support/tickets/{ticketID}` | `support.manage` | `{status?, priority?}`；状态 `OPEN/PENDING/RESOLVED/CLOSED`，优先级 `LOW/NORMAL/HIGH` |

工单响应：

```json
{
  "id": "...", "product_id": "...", "product_name": "...", "entitlement_id": "...",
  "category": "DOWNLOAD", "subject": "...", "status": "OPEN", "priority": "NORMAL",
  "buyer_label": "权益 ···A1B2", "message_count": 2, "last_message_preview": "...",
  "last_message_at": "...", "created_at": "...", "updated_at": "..."
}
```

消息响应：`{id, author_kind:"BUYER"|"OPERATOR", author_label, body, created_at}`。`buyer_label` 只包含权益 ID 后缀，不存邮箱或订单信息。创建、回复与状态变更写入租户审计：`TICKET_CREATED`、`TICKET_REPLIED`、`TICKET_STATUS_CHANGED`（`resource_type='support_ticket'`）。

**SLA 与附件（v0.7.0）**：工单响应增加 `first_response_due`、`resolve_due`、`first_responded_at`（创建时快照 24h 首响 / 72h 解决，运营首次回复写入 `first_responded_at`）。详情响应额外返回 `attachments`，每条消息也带 `attachments`。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/api/v1/support/tickets/{ticketID}/attachments` | 买家上传，multipart 字段 `file`；≤10 MiB；PNG/JPEG/PDF/TXT/ZIP；每单最多 10 个；限流 10 次/小时/凭证 |
| `GET` | `/api/v1/support/attachments/{attachmentID}` | 买家下载，返回值流与 `Content-Disposition`；不缓存 |
| `POST` | `/api/v1/cp-7f3c/support/tickets/{ticketID}/attachments` | 运营上传，`support.manage`；限流 30 次/小时/会话 |
| `GET` | `/api/v1/cp-7f3c/support/attachments/{attachmentID}` | 运营下载，`support.read`；租户隔离 |

附件错误码：`invalid_attachment`(400)、`attachment_too_large`(413)、`attachment_type_unsupported`(415)、`upload_type_mismatch`(415，内容与扩展名不符)、`upload_archive_rejected`(400，ZIP 结构不安全)、`attachment_limit_reached`(409)、`ticket_closed`(409)。附件保存在本地私有存储（`STORAGE_DIR` 的 `tenants/{tenant_id}/support/{ticket_id}/{attachment_id}`），原文件名只作展示，不进入存储路径。v0.8.0 起附件同样做魔数与 ZIP 结构校验（png/jpeg/pdf/txt/zip）。

### 5.6 运营通知中心

站内通知由数据库触发器产生，覆盖新工单、买家回复、Webhook 退款收权与下载失败；不做外发，不发邮件。

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/v1/cp-7f3c/notifications?unread_only=true&limit=&offset=` | `activity.read` | `{items, total, unread, limit, offset, has_more}`，按时间倒序 |
| `POST` | `/api/v1/cp-7f3c/notifications/read` | `activity.read` | `{ids?: string[], all?: boolean}`；`all=true` 或省略 ids 标记全部已读；返回 `{unread}` |

通知结构：`{id, kind, title, body, resource_type, resource_id, read_at, created_at}`。`kind` 取值 `TICKET_CREATED`、`TICKET_REPLIED`、`REFUND_APPLIED`、`DOWNLOAD_FAILED`；`resource_type` 为 `support_ticket`、`refund_order` 或 `download_event`。已读只写 `read_at`，不删除记录。`unread_only=true` 时 `total` 等于 `unread`，否则为该租户全部通知数；`POST` 空请求体返回 `invalid_json`。

## 6. 状态与错误码

| 类别 | 值 |
| --- | --- |
| 商品状态 | `DRAFT` / `ACTIVE` / `ARCHIVED` |
| 版本状态 | `DRAFT` / `PUBLISHED` / `ARCHIVED` |
| 兑换码状态 | `ASSIGNED` / `REDEEMED` / `SUSPENDED` / `REFUNDED` / `REVOKED` / `EXPIRED` |
| 权益状态 | `ACTIVE` / `SUSPENDED` / `REVOKED` / `EXPIRED` |
| 注册申请 | `PENDING` / `REVIEWING` / `APPROVED` / `REJECTED` |
| 售后工单 | `OPEN` / `PENDING` / `RESOLVED` / `CLOSED`（优先级 `LOW` / `NORMAL` / `HIGH`） |

高频错误码：`operator_auth_required`、`operator_permission_required`、`rate_limited`、`invalid_code_format`、`code_expired`、`code_not_refundable`、`release_in_use`、`asset_immutable`、`delivery_asset_required`、`download_limit_reached`、`invalid_pagination`、`invalid_member`、`member_exists`、`member_not_found`、`member_self_forbidden`、`member_owner_protected`、`invalid_password`、`invalid_current_password`、`session_not_found`、`invalid_audit_filter`、`invalid_invitation`、`invitation_expired`、`invitation_used`、`invalid_mfa_code`、`mfa_challenge_invalid`、`mfa_already_enabled`、`mfa_setup_required`、`mfa_not_enabled`、`invalid_download_filter`、`invalid_webhook_payload`、`invalid_signature`、`webhook_timestamp_invalid`、`refund_webhook_disabled`、`invalid_ticket_input`、`invalid_ticket_status`、`invalid_ticket_priority`、`ticket_not_found`、`ticket_closed`、`invalid_attachment`、`attachment_too_large`、`attachment_type_unsupported`、`attachment_limit_reached`、`invalid_product_filter`、`asset_type_unsupported`、`upload_type_mismatch`、`upload_archive_rejected`、`invalid_audit_export`、`invalid_security_settings`、`mfa_required_self`、`mfa_enrollment_required`、`invalid_webhook`、`webhook_not_found`、`webhook_limit_reached`、`export_not_found`、`export_limit_reached`。

权限点：`product.read`、`product.write`、`product.publish`、`fulfillment.write`、`code.issue`、`code.manage`、`activity.read`、`member.read`、`member.manage`、`audit.read`、`application.read`、`application.review`、`settings.read`、`settings.manage`、`support.read`、`support.manage`、`webhook.read`、`webhook.manage`。OWNER 与 ADMIN 拥有成员管理、审计日志与 Webhook 权限；售后工单对 OWNER / ADMIN / FULFILLMENT 开放回复与状态管理，EDITOR 与 ANALYST 只读。

## 7. 集成建议

- 先 `GET /api/v1/meta` 记录版本，再执行业务调用，便于日志对齐。
- 对 `429` 按 `Retry-After` 退避；不要立即重试。
- 兑换接口幂等：同一兑换码重复请求返回同一权益凭证。
- 轮询版本更新时使用 `GET /api/v1/delivery` 的 `product.current_release_version`。
- 文件完整性用交付响应的 `sha256` 校验；下载地址短时有效，不要持久化。
