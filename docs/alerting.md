# 告警与可观测闭环

本文覆盖 NOVER 单实例自托管部署的**告警规则、阈值理由与逐条处置步骤**。规则文件是
[deploy/prometheus/nover.rules.yml](../deploy/prometheus/nover.rules.yml)，控制台侧的
同一份存储观测通过 `GET /api/v1/<OPERATOR_API_PATH>/ops/health` 呈现（见第 2 节）。

对应关系：

| 面 | 位置 | 用途 |
| --- | --- | --- |
| 机器可读 | `GET /metrics`（Prometheus 文本） | 抓取、规则计算、长期趋势 |
| 人可读 | 控制台顶部运营健康条（`/ops/health`） | 值班人当场确认，不用开 Prometheus |
| 规则 | `deploy/prometheus/nover.rules.yml` | 9 条规则，4 个 group |

## 1. 数据来源与降级语义

`/metrics` 由 API 进程直接渲染，分两段：

1. **进程内 HTTP 指标**（请求计数、in-flight、uptime、build info）：永远不会因为数据库故障而消失。
2. **运营 gauge**（Webhook 投递、审计导出、活跃权益、可兑换码、存储）：每次抓取跨租户读
   PostgreSQL，**2 秒超时**。任一查询失败时只输出 `nover_operational_metrics_ok 0`，
   其余运营 gauge **不再输出**，因此监控侧不会读到过期或编造的数字。HTTP 指标照常返回，
   抓取本身不会 503。

同一套聚合也用于 `GET /ops/health`（控制台健康条，一次请求拿到计数 + 存储）：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `storage_used_bytes` | int | 私有卷已用字节 = 交付文件 `assets.size_bytes` + 工单附件 `support_ticket_attachments.size_bytes`，跨租户求和 |
| `storage_soft_limit_bytes` | int | 软配额，来自 `STORAGE_SOFT_LIMIT_BYTES`；`0` 表示未配置 |
| `storage_usage_ratio` | float | `used / soft_limit`，夹在 0–1（超配额时恒为 1，不表示实际倍数） |
| `storage_over_soft_limit` | bool | 真正超过已配置的软配额（未配置时恒为 false） |
| `storage_error` | bool | 聚合读不出来的降级标记：字节归 0、ratio 0、over=false，**其余计数不受影响，HTTP 仍是 200** |

两条不变量：

- **软配额只观测，绝不阻断上传**。超限的唯一后果是告警和健康条上的一条 chip。
- **审计导出产物不计入存储用量**：它是 `maintenance` 会清理的临时后台产物，把它算进来会让
  配额与实际需要备份的卷容量脱节。

## 2. 指标清单

| 指标 | 类型 | 含义 / 备注 |
| --- | --- | --- |
| `nover_http_requests_total{method,route,status}` | counter | `route` 是 chi 路由模板（不是原始 URL），`status` 是字符串标签 |
| `nover_http_requests_in_flight` | gauge | 当前并发处理数 |
| `nover_uptime_seconds` | gauge | 进程运行秒数；**同时也是进程存活的指纹** |
| `nover_build_info{version,commit}` | gauge | 恒为 1，用于确认线上版本 |
| `nover_operational_metrics_ok` | gauge | 1=运营快照读取成功，0=失明 |
| `nover_webhook_deliveries{status}` | gauge | `PENDING/DELIVERED/FAILED/DEAD` 四个状态**恒定输出**（未出现过也输出 0） |
| `nover_audit_exports{status}` | gauge | `PENDING/RUNNING/DONE/FAILED`，同上恒定输出 |
| `nover_entitlements_active` | gauge | `ACTIVE` 且未过期的权益数 |
| `nover_redeem_codes_available` | gauge | `ASSIGNED` 且未过期的兑换码数 |
| `nover_storage_used_bytes` | gauge | 交付文件 + 工单附件字节，跨租户 |
| `nover_storage_asset_bytes` | gauge | 仅交付文件字节 |
| `nover_storage_attachment_bytes` | gauge | 仅工单附件字节 |
| `nover_storage_soft_limit_bytes` | gauge | 软配额；0=未配置 |
| `nover_storage_usage_ratio` | gauge | 0–1，保留 4 位小数，上限截断为 1 |
| `nover_storage_over_soft_limit` | gauge | 0/1 布尔型 gauge（不是 bool 类型，规则里用 `== 1`） |

## 3. 规则与阈值

规则文件里的 9 条规则（`job="nover-api"`）：

| 告警 | 表达式要点 | `for` | severity | 阈值理由 |
| --- | --- | --- | --- | --- |
| `NoverApiDown` | `up{job="nover-api"} == 0` | 2m | critical | 2 分钟足够跨过一次瞬时重启，又不会让宕机静默 |
| `NoverApiNotScraped` | `absent(nover_uptime_seconds)` | 5m | warning | `up==0` 覆盖不到“目标被从配置里删掉”，这种静默失效最常见 |
| `NoverApi5xxRateElevated` | 5xx 占比 > 2% | 15m | warning | 单次部署抖动会短暂抬高 5xx，15 分钟才代表真问题 |
| `NoverApi5xxRateHigh` | 5xx 占比 > 10% | 10m | critical | 交付/兑换主链路大面积失败，值班需立刻介入 |
| `NoverOperationalMetricsBlind` | `nover_operational_metrics_ok == 0` | 10m | warning | 失明时下面的运营告警全部不可信，必须先行修复 |
| `NoverWebhookDeadLetter` | `nover_webhook_deliveries{status="DEAD"} > 0` | 15m | critical | DEAD 是重试已耗尽，外部系统已经漏事件 |
| `NoverAuditExportFailed` | `nover_audit_exports{status="FAILED"} > 0` | 15m | warning | 导出失败是取证/合规缺口，不是在线故障 |
| `NoverStorageOverSoftLimit` | `over_soft_limit == 1 and soft_limit_bytes > 0` | 30m | warning | 软配额本身是提前量，留 30 分钟给扩容窗口 |
| `NoverStorageUsageRatioHigh` | `usage_ratio > 0.9 and soft_limit_bytes > 0` | 30m | warning | 在配额还没破之前先响一次，避免“刚报警就写满” |

> 为什么存储告警都带 `soft_limit_bytes > 0`：未配置配额时 ratio 恒为 0、over 恒为 false，
> 但 `over_soft_limit == 1` 这个条件在别的实现里可能被误读，显式加条件更稳。
>
> `nover_storage_usage_ratio` 上限是 1，所以“超配额多少倍”要从
> `nover_storage_used_bytes / nover_storage_soft_limit_bytes` 直接算，不要读 ratio。

软配额怎么设：取私有卷容量的 **80%** 做 `STORAGE_SOFT_LIMIT_BYTES`，剩下 20% 留给工单附件、
备份快照和 `pg_dump` 中间文件。未配置（0）等于关闭这条告警，**不建议在生产保持 0**。

告警路由建议：`severity="critical"` 走即时通知（IM/短信），`severity="warning"` 走值班队列
当日处理；两者都带 `runbook` 注解，指向本文对应小节。

## 4. 处置步骤
### NoverApiDown
1. 确认抓取链路：`curl -sf http://127.0.0.1:48080/healthz`；curl 失败说明进程/容器不在。
2. 看容器：`docker compose ps`、`docker compose logs --tail=200 api`。启动即退出常见原因：
   `DATABASE_URL` 连不上、迁移 checksum 不一致、生产环境仍用示例密钥（配置校验会 fail fast）。
3. 数据库侧：`docker compose ps db`，必要时 `docker compose logs --tail=100 db`，确认 PostgreSQL
   已 ready 后再重启 API（API 启动会自动迁移）。
4. 恢复判定：`/healthz` 200、`up{job="nover-api"}` 回到 1、`nover_uptime_seconds` 重新增长。
5. 收尾：若宕机期间有兑换码签发/交付请求，事后核一次审计日志。

### NoverApiNotScraped
1. 在 Prometheus 侧查 targets：目标是否还在 `scrape_configs`/服务发现结果里。
2. 抓取 URL 是否为 `http://<api>:48080/metrics`；反向代理若限制了 `/metrics`，抓取会 403/404，
   此时 `up` 仍为 1 但样本为空——属于本告警的典型形态。
3. 修好配置后 reload；确认 `nover_build_info` 的 `version/commit` 与线上期望一致。

### NoverApi5xxRate
1. 按 route 定位：`curl -s http://127.0.0.1:48080/metrics | grep nover_http_requests_total`，
   或查 `topk(5, sum by (route,status) (rate(nover_http_requests_total{status=~"5.."}[5m])))`。
2. 5xx 集中在下游：`/readyz`（数据库）、`/ops/health`（聚合超时，2s）、交付下载（私有卷 IO）。
3. 看日志：`docker compose logs --tail=300 api`，错误码语义见 [docs/api.md](api.md)。
4. 数据库连接池打满或迁移未完成时，优先 `docker compose --profile ops run --rm migrate -status`。
5. 收尾：确认比例回落到 2% 以下并持续 15 分钟；把导致 5xx 的 route 记进事后复盘。

### NoverOperationalMetricsBlind
1. 这是“监控失明”，先按 `NoverApiDown`/`NoverApi5xxRate` 的思路确认数据库是否可读。
2. 手工验证：`curl -s http://127.0.0.1:48080/metrics | grep nover_operational_metrics_ok`。
3. 手工验证业务查询：`/ops/health` 是否返回 200；若返回 200 而 `storage_error=true`，说明只是
   存储聚合慢/失败（例如 `assets` 表扫描超过 2s），不是整库故障。
4. 修好后确认 Webhook/导出/存储 gauge 重新出现；期间的死信与导出失败需要在恢复后重新判定。

### NoverWebhookDeadLetter
1. 控制台“出站 Webhook”列表，筛 `DEAD`，看最近一次响应码与错误体（对端 4xx 通常是签名/路径问题，
   5xx/超时是对端不可用）。
2. 若对端已恢复：单条重投（`POST /webhooks/deliveries/{deliveryID}/replay`）或按条件批量重投
   （`POST /webhooks/deliveries/replay-bulk`）。批量重投前先确认对端幂等。
3. 若对端长期不可用：更新 endpoint 目标地址或轮换签名密钥后，再重投。
4. 收尾：`nover_webhook_deliveries{status="DEAD"}` 回到 0（或已确认为历史遗留并记录原因），
   同时核对对端是否已收到补投事件。

### NoverAuditExportFailed
1. 控制台“审计日志”里找 `FAILED` 的导出任务，看失败原因（多是临时目录不可写或磁盘空间不足）。
2. 失败的异步导出不支持原地重试：直接**新建**一次导出（`POST /audit-exports`，参数为同一时间窗），
   `PENDING` 任务可用 `DELETE /audit-exports/{id}` 取消。
3. 检查临时目录与卷空间（导出产物与 `maintenance` 清理策略相关），必要时先跑
   `docker compose --profile ops run --rm maintenance` 的 dry-run 看可回收量。
4. 收尾：拿到新导出产物，`nover_audit_exports{status="FAILED"}` 回到 0。

### NoverStorageOverSoftLimit
1. 确认数字：`curl -s http://127.0.0.1:48080/metrics | grep -E '^nover_storage_'`，或控制台
   健康条上的“存储超配额”chip（点击直达部署设置）。
2. 看构成：`nover_storage_asset_bytes` 与 `nover_storage_attachment_bytes` 谁在涨。交付文件涨是
   正常业务增长，附件涨多半是工单堆积。
3. 先回收：`docker compose --profile ops run --rm maintenance`（默认 dry-run，只统计；确认后再
   `-apply`）。注意已发布版本的资产**不可删除**（不变量），维护命令只清孤儿文件与保留期外数据。
4. 再扩容：给 `private-assets` 卷扩容量后，同步把 `STORAGE_SOFT_LIMIT_BYTES` 调到新容量的 80%。
5. 收尾：确认 `nover_storage_over_soft_limit` 回到 0，并记录本轮增长速率用于下季度容量规划。

### NoverStorageUsageRatioHigh
1. 与上一条同源，但发生在**破配额之前**：先按上一节第 2 步看构成，判断是短期尖峰还是趋势。
2. 短期尖峰（一次大版本上传）：确认上传完成后比例回落即可，无需动作。
3. 趋势性增长：立刻排扩容窗口；软配额不要调到接近卷容量，否则告警失去提前量。
4. 收尾：比例稳定在 80% 以下；若长期高位，考虑把工单附件保留期与 `maintenance` 策略一起收紧。

## 5. 验证与演练

规则文件语法（Prometheus 2.x 自带 promtool）：

```bash
promtool check rules deploy/prometheus/nover.rules.yml
```

接口侧字段（不依赖 Prometheus）：

```bash
# 运营会话
TOKEN=<operator-session>
curl -s -H "Authorization: Bearer $TOKEN" \
  http://127.0.0.1:48080/api/v1/cp-7f3c/ops/health | jq '{storage_used_bytes,storage_soft_limit_bytes,storage_usage_ratio,storage_over_soft_limit,storage_error}'
```

演练存储告警（不改业务代码，只动环境变量）：

1. 在部署环境把 `STORAGE_SOFT_LIMIT_BYTES` 设成一个略小于当前用量的值，重启 API。
2. 等一次抓取：`nover_storage_over_soft_limit` 应为 1、`nover_storage_usage_ratio` 应为 1，
   控制台健康条出现“存储超配额 xx%”chip，点击跳到 `#settings`。
3. 把配额调回正常值（卷容量 80%），确认 chip 消失、`is-ok` 布局恢复原样。
4. 若想看降级路径：临时让数据库不可达（`docker compose stop db`），确认 `/ops/health` 仍返回
   200、`storage_error=true`、其余计数与权限不变，健康条**不**因此报错。

## 6. 已知盲区

- 没有延迟直方图：只有计数与 in-flight，p95/p99 需要用反向代理或日志侧统计。
- `/readyz` 不是 Prometheus 指标：要精确探测数据库就绪，需要 blackbox exporter 之类的探针，
  本文规则只覆盖“进程/抓取是否在线”。
- 运营 gauge 只跨租户汇总、无租户标签：单租户异常要靠控制台 `activity.read` 视图定位。
- 单实例假设：多实例部署时 `nover_http_requests_total` 等进程内计数需要按 `instance` 聚合，
  存储与运营 gauge 各自抓取同一份数据库，可安全相加/取最大值。
