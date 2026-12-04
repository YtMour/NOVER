# 运维手册（Operations）

本文覆盖自托管单实例 NOVER 的部署、迁移、清理、备份与排障。API 契约见[接口说明](api.md)，开发流程见[开发指南](development.md)。

## 1. 运行拓扑

```text
storefront（web/:45173） ─┐
console（console/:46173） ─┼─ Go API :48080 ─ PostgreSQL :5433（仅回环）
                           └─ private-assets 卷（交付文件）
```

Compose 默认只绑定回环地址，公网部署必须在前面加 TLS 反向代理（Caddy/Nginx），并替换全部示例密钥。

## 2. 关键环境变量

| 变量 | 作用 | 生产要求 |
| --- | --- | --- |
| `APP_ENV` | 运行环境 | `production` |
| `POSTGRES_*` / `DATABASE_URL` | 数据库 | 强密码、独立实例、备份 |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | 首次引导账号 | 不使用 `admin/admin` |
| `OPERATOR_TOKEN_KEY` | 运营会话签名 | ≥32 字符随机值，独立保管 |
| `OPERATOR_TOKEN_KEY_PREVIOUS` | 轮换窗口的旧签名密钥 | 可选；非空需 ≥32 字符，轮换结束后清空 |
| `REDEEM_HMAC_KEY` | 兑换码 HMAC | ≥32 字符随机值 |
| `ACCESS_TOKEN_KEY` | 交付凭证签名 | ≥32 字符随机值 |
| `ALLOWED_ORIGINS` | CORS 白名单 | 精确域名，逗号分隔 |
| `OPERATOR_WEB_PATH` / `OPERATOR_API_PATH` | 非标路径 | 构建/启动时确定 |
| `STORAGE_DIR` | 私有文件根目录 | 挂载持久卷 |
| `STORAGE_SOFT_LIMIT_BYTES` | 存储软配额（字节） | 默认 0 不设限；只告警不阻断，建议取卷容量 80% |
| `MAX_UPLOAD_BYTES` | 上传上限 | 与反向代理限制一致 |
| `APP_VERSION` / `GIT_COMMIT` / `BUILD_TIME` | 构建元数据 | 发布流水线注入 |

`APP_ENV=production` 会拒绝仓库示例密钥；这只是一道基础保护，仍需自行确认密码强度与密钥轮换。

## 3. 首次部署检查

- [ ] 复制 `.env.example` 为 `.env`，替换数据库、管理员、三组密钥与 Origin。
- [ ] 通过 TLS 反向代理暴露 `web`、`console`、`api`，API 不直接暴露公网。
- [ ] 控制台域名加访问限制（IP allowlist / SSO）。
- [ ] 创建 `private-assets` 与 `postgres-data` 卷的备份策略。
- [ ] 验证 `/healthz`、`/readyz`、`/metrics`、`/api/v1/meta` 返回正常。
- [ ] 登录控制台后在“部署设置 → 系统状态”确认版本、迁移 applied/pending/latest、数据库延迟与存储可写。
- [ ] 运行一次业务冒烟（见开发指南），随后清理夹具。
- [ ] 记录当前版本、迁移状态与备份恢复步骤。

## 4. 数据库迁移

API 启动时自动执行 `server/internal/db/migrations/`：

- `schema_migrations` 记录已应用版本与校验和；
- 历史安装会自动识别并标记基线；
- 校验和不匹配会拒绝启动（防止就地修改旧迁移）；
- 迁移在单事务内执行，失败整体回滚。

也可以手工查看/应用迁移：

```bash
docker compose --profile ops run --rm migrate -status
docker compose --profile ops run --rm migrate -apply
```

发布顺序建议：先备份数据库 → 部署新镜像 → 观察启动日志 `database migrations applied` → 验证 `/readyz` 与 `/api/v1/cp-7f3c/system/status`。完整升级/回滚流程见[升级指南](upgrade.md)。

## 5. 维护清理

```bash
# 干跑：只统计，不改数据
docker compose --profile ops run --rm maintenance

# 执行
docker compose --profile ops run --rm maintenance -apply

# JSON（适合 cron / 采集）
docker compose --profile ops run --rm maintenance -json
```

| 项目 | 行为 |
| --- | --- |
| 过期会话 | 删除超过 1 天过期的会话；删除撤销超过 30 天的会话 |
| 过期下载票据 | 删除过期超过 1 天的票据 |
| 过期兑换码 | `ASSIGNED` 且已过期的标记为 `EXPIRED`（保留历史） |
| 过期权益 | `ACTIVE` 且已过期的标记为 `EXPIRED` |
| 孤儿文件 | 删除无数据库引用且超过 24 小时的文件；包含工单附件（`tenants/*/support/*`），摘要字段 `orphan_support_attachments` |
| 空目录 | 清理已空的租户/资源目录 |

建议每日 cron：

```cron
30 3 * * * cd /srv/nover && docker compose --profile ops run --rm maintenance -apply >> /var/log/nover-maintenance.log 2>&1
```

清理只处理过期与无引用数据；不会删除有效权益、已发布文件或审计事件。

## 5.1 运营令牌轮换

`OPERATOR_TOKEN_KEY` 用于运营会话签名，轮换会让旧会话逐步失效。v0.8.0 起支持双密钥窗口：

1. 生成新密钥（≥32 字符），把当前值暂存到 `OPERATOR_TOKEN_KEY_PREVIOUS`，新值写入 `OPERATOR_TOKEN_KEY`。
2. 重启 API；新会话用新密钥签名，旧会话经 previous 回退仍可验证。
3. 等待超过一个会话有效期（当前固定 8 小时），期间观察登录与审计异常。
4. 清空 `OPERATOR_TOKEN_KEY_PREVIOUS` 并再次重启；此后旧密钥签发的会话全部失效。

回滚：把两个变量换回旧值即可恢复原签名密钥（新密钥下签发的会话会失效，需重新登录）。轮换不影响 `ACCESS_TOKEN_KEY` 签发的买家交付链接（服务端按哈希查找，不依赖重新计算），但重新兑换/签发会生成新链接。

## 5.2 强制 MFA

控制台「账户与安全 → 强制两步验证」（`PUT /api/v1/cp-7f3c/security`，需 `settings.manage`）可开启租户级 `require_mfa`：

- 开启前当前操作者必须自己已启用 MFA，否则返回 `409 mfa_required_self`，避免把自己锁在门外。
- 开启后，未配置 MFA 的成员登录返回 `403 mfa_enrollment_required`，不会创建会话；已配置的成员照常两步挑战。
- 已登录会话不会立即失效；如需立即收紧，可在成员管理中撤销会话或等会话到期。
- 关闭开关立即恢复为“MFA 可选”。

建议先给所有管理员配置 MFA 并验证恢复码，再开启租户强制。若误开启且无人能登录，可由运维直接在数据库中执行 `UPDATE tenants SET require_mfa=false WHERE id='...'` 解围。

## 6. 备份与恢复

当前尚未提供自动化备份工具，最小可靠流程如下；仓库已提供 `scripts/ops/backup.ps1` 与 `restore.ps1`（见 [scripts/ops/README.md](../scripts/ops/README.md)）作为可重复执行的版本，仍建议定期做恢复演练。

### 备份

```bash
docker compose exec -T db pg_dump -U nover -d nover -Fc > nover-$(date +%F).dump

docker run --rm -v nover_private-assets:/data -v "$PWD":/backup alpine \
  tar czf /backup/private-assets-$(date +%F).tar.gz -C /data .
```

数据库与文件卷必须成对备份，否则会出现元数据存在但文件缺失（或反之）。

### 恢复

```bash
docker compose stop api web console
docker compose exec -T db pg_restore -U nover -d nover --clean --if-exists < nover-YYYY-MM-DD.dump
docker run --rm -v nover_private-assets:/data -v "$PWD":/backup alpine \
  sh -c "rm -rf /data/* && tar xzf /backup/private-assets-YYYY-MM-DD.tar.gz -C /data"
docker compose up -d
```

恢复后验证：登录控制台、公开目录、兑换交付、下载票据、`/api/v1/meta` 版本。建议每季度做一次全新机器演练。

> 注意：卷名以 `docker volume ls` 实际输出为准（通常是 `<项目名>_private-assets`）。

## 7. 日志与可观测性- API 输出结构化 JSON 日志（`log/slog`），每请求一行：`request_id`、`method`、`path`、`route`、`status`、`bytes`、`duration_ms`、`ip`。
- 每个响应带 `X-Request-Id`；错误响应同时带统一错误码。
- `/healthz` 为进程存活，`/readyz` 为数据库就绪，`/api/v1/meta` 返回版本/提交/环境。
- `GET /metrics` 提供 Prometheus 文本指标（请求计数、in-flight、运行时长、构建信息，以及 v0.10.11 的 Webhook 投递、审计导出、活跃权益、可兑换码 gauge，v0.10.12 的存储用量/软配额 gauge）；公网部署应在反向代理限制访问。运营 gauge 每次抓取跨租户读 PostgreSQL，2s 超时，失败时 `nover_operational_metrics_ok 0` 且不影响 HTTP 指标。
- 存储软配额 `STORAGE_SOFT_LIMIT_BYTES`（字节，默认 0=不设限）：只用于观测与告警，**不会阻断上传**。用量 = 交付文件 + 工单附件，跨租户；审计导出产物不计入（由 `maintenance` 清理）。建议设为卷容量的 80%，配合 `nover_storage_over_soft_limit == 1` 告警，再人工扩容或清理。
- 健康检查请求不写访问日志，`/metrics` 抓取不计入指标自身。
- 当前没有告警与追踪接入；生产化前应补 Prometheus/OpenTelemetry 或托管日志告警。

## 8. 限流与容量

- 登录、兑换、上传、票据、加入申请均按客户端 IP 限流（登录 30 次/分钟、MFA 验证 20 次/分钟、邀请/重置创建 30 次/小时、邀请接受 10 次/小时，兑换 12 次/分钟，上传 30 次/分钟，票据 60 次/分钟，加入申请 5 次/小时），超限返回 `429` 与 `Retry-After`。
- 默认进程内计数（重启清零、多实例不共享）。配置 `REDIS_URL` 后，上述计数改由 Redis `INCR` 共享，多副本同配额；未配置时与 v0.8.0 一致。
- Redis 为可选依赖：连接超时 2s、命令超时 1s；不可用时自动回退进程内并只记录一次 warning，随后 30 秒内不再尝试；`/readyz` 附带 `redis: ok|unavailable`，但不会因 Redis 故障返回 503。
- 被拒请求在 Redis 侧已计数（只会更严）；回退窗口内各实例各自计数，最坏情况等于“每实例一份配额”。
- 上传默认上限 500MB，反向代理需同步放宽请求体与超时。
- 单实例目标规模：小型团队与数百订单量级；更大规模需评估对象存储、队列与只读副本。

## 8.1 出站 Webhook 运维

- **SSRF 边界（v0.9.2）**：保存、修改、测试与投递都会解析目标地址并拒绝私网、链路本地、CGNAT 与未指定地址；生产环境连回环与 198.18.0.0/15 fake-ip 段也拒绝，开发/测试环境保留回环与 fake-ip 段便于本地接收器。投递时 `DialContext` 会再次校验解析结果，DNS rebinding 不能落到内网。Webhook 投递直连目标、不读取 `HTTP(S)_PROXY`，避免代理把请求带到内网；需要出网代理的部署应在网络层放行 API 容器。

- 控制台「出站 Webhook」可配置端点、订阅事件（`refund.applied` / `ticket.created` / `ticket.replied`）、启停、测试、轮换 secret 与重放死信。
- secret 只在创建/轮换时显示一次；库里是 AES-GCM 密文（与 MFA secret 同源密钥）。丢失必须轮换，不能找回。
- 投递由 API 进程内的 dispatcher 每 5 秒执行，失败退避 30s/2m/10m/1h/6h，第 5 次进入 `DEAD`；`/webhooks/deliveries` 可按状态与端点筛选并重放。
- 接收端必须校验 `X-NOVER-Signature`（HMAC-SHA256，签名串 `timestamp.body`）与 `X-NOVER-Timestamp` 时钟偏差；建议按 `X-NOVER-Delivery` 幂等。
- 多实例部署时各实例都会轮询；dispatcher 在事务内 `FOR UPDATE OF d SKIP LOCKED` 领取并写入 `locked_at/locked_by`，HTTP 期间保持 10 分钟租约，因此同一投递只会发一次；worker 崩溃留下的过期租约会被其他实例回收。`PUT` 停用端点会取消其 PENDING 投递；轮换 secret 会把这些投递置 FAILED，需更新接收端后重放。
- **软删除（v0.10.0）**：`DELETE /webhooks/{id}` 只标记 `deleted_at` 并禁用，端点立即从列表消失、不再投递，历史和审计关联保留；排队中的 PENDING 投递置 FAILED（`endpoint deleted`）。对已删除端点重放返回 `409 webhook_disabled`，需要恢复请新建端点并更新接收端。
- **健康检查**：控制台顶部健康条读取 `GET /ops/health`（`activity.read`），汇总失败/死信投递、失败/进行中导出、逾期与未首响工单；计数按租户隔离，每分钟自动刷新，异常项可直接跳转到已过滤页面。

## 8.2 后台任务与异步导出

- `cmd/api` 启动时同时拉起任务 worker（2 秒轮询）与 Webhook dispatcher；任务表 `background_jobs` 用 `FOR UPDATE SKIP LOCKED` 原子领取，失败按 30s/1m/2m 退避，3 次后 `FAILED`；`RUNNING` 超过 15 分钟视为进程崩溃并被重新领取。
- 审计页「后台生成大导出」创建 `AUDIT_EXPORT` 任务，文件写入 `STORAGE_DIR/tenants/{tenant}/exports/`，24 小时过期；单任务上限 200000 行，每租户最多 3 个 PENDING/RUNNING 任务（`409 export_limit_reached`）。过期文件由 `maintenance` 按孤儿文件规则（无数据库引用且超过 24 小时）清理，建议定期跑 dry-run 后 `-apply`。
- 任务失败原因在控制台与 `GET /audit-exports/{id}` 的 `last_error` 中可见；排队任务可用 `DELETE /audit-exports/{id}` 取消（仅 PENDING，写入 `cancelled by operator`），失败重试仍由 worker 自动进行，不提供手工重跑接口。
- 单实例即可运行；多副本同时运行 worker 时由数据库领取保证不重复执行。

## 9. 故障排查

| 症状 | 排查 |
| --- | --- |
| 容器启动即退出 | `docker compose logs api`，多为 `DATABASE_URL` 或密钥长度错误 |
| 迁移校验和错误 | 有人修改了已发布迁移；恢复该文件并新增迁移 |
| 控制台 401/403 | 会话过期、成员非 ACTIVE 或权限点不足 |
| 兑换 410 | 码已过期/撤销/已兑换到无效权益 |
| 下载 410/404 | 票据过期、权益暂停、文件被移除或路径非法 |
| 上传失败 | 体积限制、磁盘空间、版本不是草稿 |
| 目录与状态异常 | 检查 `ALLOWED_ORIGINS` 与前端同源代理 |

## 10. 已知运维限制

- 无自动化备份/恢复与租户级导出；
- 无对象存储/S3 适配与上传病毒扫描；
- 无生产级 RLS 与多租户配额；
- 下载票据在 5 分钟内可重复使用，额度按签发票据计数。
