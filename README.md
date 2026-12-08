<table>
  <tr>
    <td width="190" valign="middle" align="center">
      <img src="docs/assets/brand-mark.jpg" width="150" alt="NOVER" />
    </td>
    <td valign="middle">
      <h1>知屿 NOVER</h1>
      <p><b>卖出去之后，剩下的交给它。</b></p>
      <p>数字产品交付空间 · 兑换码入场 · 私有下载 · 版本更新 · 售后与退款</p>
      <p><a href="CHANGELOG.md"><img src="https://img.shields.io/badge/version-0.10.17-17191c" alt="Version" /></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-5b7085" alt="License" /></a> <a href="docker-compose.yml"><img src="https://img.shields.io/badge/docker%20compose-ready-a7b9cb" alt="Docker" /></a> <a href="docs/operations.md"><img src="https://img.shields.io/badge/self--hosted-yes-9aa4a9" alt="Self-hosted" /></a></p>
    </td>
  </tr>
</table>

---

你在闲鱼、独立站或私域卖数字产品——源码、模板、字体、素材、插件。
成交之后，你要发文件、记谁买过、处理更新、应付售后和退款。

**NOVER 把这一段接过去**：发货一串兑换码，买家自己来领；文件不公开、下载有记录、退款即收权。

![买家首页](docs/assets/storefront-home.jpg)

## 为什么好用

- 🎟️ **一串码就是门票** — 买家点链接自动填码，不用手抄 26 位字符
- 🔒 **文件不裸奔** — 私有存储 + 5 分钟短链接，每次下载留追踪码
- 🔄 **更新不用重发** — 新版本发布，有效期内买家自己就能拿到
- ↩️ **退款立刻收权** — 手工退款或外部平台回调，权限同步失效
- 🔎 **丢了链接也能找回** — 查兑换码状态，生效中的重新签发门票
- 💬 **售后有据可查** — 工单、回复、附件、SLA 都在同一个地方
- 📊 **看得见在发生什么** — 兑换、下载、退款、热门商品、临期兑换码

## 三分钟跑起来

```bash
git clone https://github.com/YtMour/NOVER.git && cd NOVER
cp .env.example .env
docker compose up -d --build
```

| 打开 | 地址 |
| --- | --- |
| 🛍️ 买家端 | http://localhost:45173 |
| ⚙️ 运营后台 | http://localhost:46173/ops-7f3c |
| 🔌 接口 | http://localhost:48080 |

默认账号 `admin` / `admin`，首次启动自动创建默认空间。

> 正式部署前请替换示例密钥、启用 HTTPS 与两步验证，详见[运维手册](docs/operations.md)。

<details>
<summary><b>更多界面</b>（交付流程 / 商品页 / 后台总览）</summary>

<br />

![交付流程](docs/assets/delivery-flow.jpg)

![商品详情](docs/assets/storefront-product.jpg)

![运营总览](docs/assets/console-overview.jpg)

</details>

<details>
<summary><b>后台细节</b>（商品发布 / Webhook 运维）</summary>

<br />

![商品发布](docs/assets/console-products.jpg)

![Webhook](docs/assets/console-webhooks.jpg)

</details>

## 它适合谁

独立开发者、小团队、有稳定销量但不想自建交付系统的卖家。
**不适合**想站内收款、购物车或多商户分账的场景——NOVER 只做「成交之后」。

## 技术栈

<details>
<summary>展开查看</summary>

<br />

| 层 | 技术 |
| --- | --- |
| 买家端 | React 19 · TypeScript · Vite · Tailwind 4 |
| 运营后台 | 同栈，独立构建与端口 |
| 服务端 | Go 1.24 · chi · pgx |
| 数据 | PostgreSQL 17 |
| 部署 | Docker Compose（单机自托管） |

仓库结构：`web/` 买家端 · `console/` 运营后台 · `server/` API 与迁移 · `scripts/` 验证与运维 · `docs/` 文档。

</details>

## 文档

[产品定义](docs/product-definition.md) ·
[开发指南](docs/development.md) ·
[部署运维](docs/operations.md) · [性能基线](docs/performance.md) ·
[接口说明](docs/api.md) ·
[告警监控](docs/alerting.md) ·
[设计系统](docs/design-system.md) ·
[迭代路线](docs/roadmap.md) ·
[变更记录](CHANGELOG.md)

## 参与

欢迎 issue 和 PR。改动前请读 [AGENTS.md](AGENTS.md)（关键不变量与验证命令）。

仓库只包含平台代码与示例数据；售卖的源文件、兑换码、密钥、订单永远不会进 Git。

Apache License 2.0 · Made with care for people who ship.

<div align="center"><sub>知屿 NOVER · 一次购买，获得清晰、可追踪的数字交付。</sub></div>
