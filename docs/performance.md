# 性能基线（v0.10.17）

本页记录**可复现的测量**，不是感觉。所有数字来自本地单机 Compose（Windows，Docker Desktop），
用 `node scripts/qa/perf-smoke.mjs` 采集；更换机器的绝对值会变，**比例**才是重点。

## 怎么测

```bash
# 需要 web / console / api 已启动
node scripts/qa/perf-smoke.mjs --rounds=150 --concurrency=24
node scripts/qa/perf-smoke.mjs --json tmp/perf.json    # 落盘，便于对比两次结果
```

测量口径：

- **静态资源字节**：`Accept-Encoding: identity` 与 `gzip` 各取一次 `Content-Length`，比值即压缩收益。
- **API 延迟**：`node:http` + `keepAlive`，串行 150 次取 p50/p95；直连 API 与经 nginx 微缓存各一组。
- **吞吐**：24 并发、总量 600 次，算 RPS。
- **页面**：无头 Chrome 加载首页，读 Navigation Timing 与资源 `transferSize`；再 `reload()` 一次得到**回访**数字。

## 优化前后（同一台机器）

| 指标 | 优化前 | 优化后 | 倍数 |
| --- | --- | --- | --- |
| 首屏 JS+CSS 传输（gzip） | 554 KB（无压缩） | 176 KB | **3.2×** 更小 |
| 首屏 JS 请求数（首访） | 1 个 541 KB 大包 | 5 个分包，最大 68 KB(gz) | 并行下载 |
| 回访传输 | 260 KB | ≈0.3 KB（304/immutable） | **≈870×** 更少 |
| 回访 load 事件 | 127 ms | 19 ms | **6.7×** 更快 |
| 商品封面 | 681 KB PNG | 88 KB JPEG | **7.8×** 更小 |
| 公开目录 API p50 | 1.25–2.08 ms（直连） | 0.68–0.86 ms（缓存命中） | **1.6–2.7×** |
| 公开目录 API 吞吐 | 3.6k–5.0k RPS | 6.4k–10.7k RPS | **1.8–2.9×** |

> 说明：`10×` 只在**回访流量**与**封面图**上成立；冷启动是 3.2×，API 是 2–3×。
> 冷启动受限于 react-dom（gzip 69 KB）本身，靠工程手段压不到 10×，需要换运行时（如 Preact）才谈得上。

## 做了什么

### 静态资源

- `gzip_static` + 构建期 `gzip -9` 预压缩：命中 `.gz` 直接发送，**不再逐请求压缩**（省 CPU，省 3.2× 流量）。
- `/assets/*` 带内容哈希 → `Cache-Control: immutable, max-age=1y`；`index.html` 保持 `no-cache`。
- Vite `manualChunks`：react / react-router / tanstack-query 各自成 vendor 包，业务代码改动不再让框架缓存失效。
- 交付页（带 anime.js）与商品详情（带 markdown 渲染）改为路由级懒加载，首屏只加载真正要用的部分。

### 接口

- API 与 nginx 之间启用 `upstream keepalive`，不再每次新建 TCP 连接。
- 公开只读路径（`/api/v1/products*`、`/api/v1/spaces/*/products*`、`/seo/*`、`/sitemap.xml`、`/robots.txt`）加 nginx 微缓存 30–300 秒；带 `Authorization` 的请求不进缓存。
- 上游统一发 `Cache-Control: no-store`（安全中间件），公开读路径用 `proxy_ignore_headers` 显式接管缓存语义。
- 商品图按 ID 不可变，`proxy_hide_header Cache-Control` + `immutable` 长缓存。

### 数据

- 商品封面从 681 KB PNG 换成 88 KB JPEG（同一张图，质量 86），`og:image` 同步变小。
- 交付文件仍走短期票据，不参与页面缓存。

## 已知上限与下一步

1. **react-dom 是冷启动天花板**：gzip 69 KB，占到首屏一半。若要再快，评估 Preact 兼容层（改动面大，需单独一轮）。
2. **没有 brotli**：`nginx:alpine` 未编 brotli 模块；换 `nginx:stable-alpine` 或加模块可再省约 15%。
3. **图片只对演示图做了压缩**：商户上传仍是原图（最大 8 MB）。后续可在上传后生成 1200×630 的 WebP 派生图，页面与 OG 都用派生图。
4. **SPA 仍需下载 JS 才能渲染**：首屏 HTML 是空壳。预渲染（构建期或边缘）可以把这个数字再压一个数量级。
5. **微缓存按 URL 全文缓存**：`?q=` 组合多时命中率下降；流量上来后可加 `proxy_cache_key` 归一化或应用层缓存。
