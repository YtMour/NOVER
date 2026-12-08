/**
 * 性能冒烟（v0.10.17）
 *
 * 目的：给出可复现的数字，而不是“感觉快了”。
 *   1. 静态资源：identity vs gzip 的传输字节（首访成本）
 *   2. 公开 API：直连 vs 经 nginx 微缓存的 p50/p95 与吞吐
 *   3. 页面：DOMContentLoaded / load / LCP（无头 Chrome）
 *
 * 为什么用 node:http 而不是 fetch：Fetch 会自动解压 gzip 并隐藏传输字节，
 * 也缺少稳定 keep-alive 语义；这里直接用 http.Agent({ keepAlive: true })，
 * 单独取 Content-Length 统计真实传输量。
 *
 * 用法：
 *   node scripts/qa/perf-smoke.mjs
 *   node scripts/qa/perf-smoke.mjs --rounds=200 --concurrency=20
 *   node scripts/qa/perf-smoke.mjs --json tmp/perf.json
 */
import http from 'node:http'
import { mkdir, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const consoleRequire = createRequire(path.resolve('console/package.json'))

const args = process.argv.slice(2)
const rounds = Number((args.find((a) => a.startsWith('--rounds=')) ?? '').slice(9)) || 100
const concurrency = Number((args.find((a) => a.startsWith('--concurrency=')) ?? '').slice(14)) || 10
const jsonPath = (args.find((a) => a.startsWith('--json=')) ?? '').slice(7)

const STORE = process.env.NOVER_WEB_URL ?? 'http://127.0.0.1:45173'
const API = process.env.NOVER_API_URL ?? 'http://127.0.0.1:48080'

const agent = new http.Agent({ keepAlive: true, maxSockets: Math.max(32, concurrency * 2) })

function requestRaw(urlString, headers = {}) {
  const url = new URL(urlString)
  return new Promise((resolve, reject) => {
    const started = performance.now()
    const req = http.request(
      { hostname: url.hostname, port: url.port, path: url.pathname + url.search, method: 'GET', agent, headers },
      (res) => {
        let bytes = 0
        res.on('data', (chunk) => { bytes += chunk.length })
        res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, bytes, ms: performance.now() - started }))
      },
    )
    req.on('error', reject)
    req.end()
  })
}

function percentile(values, p) {
  if (!values.length) return 0
  const sorted = [...values].sort((a, b) => a - b)
  const index = Math.min(sorted.length - 1, Math.floor((p / 100) * sorted.length))
  return sorted[index]
}

async function measure(url, count = rounds) {
  const samples = []
  for (let i = 0; i < count; i += 1) {
    const { ms } = await requestRaw(url)
    samples.push(ms)
  }
  return {
    p50: +percentile(samples, 50).toFixed(2),
    p95: +percentile(samples, 95).toFixed(2),
    min: +Math.min(...samples).toFixed(2),
  }
}

async function throughput(url, total = rounds * 4) {
  const started = performance.now()
  let done = 0
  let failed = 0
  async function worker() {
    while (done + failed < total) {
      const slot = done + failed
      if (slot >= total) return
      done += 1
      try {
        const res = await requestRaw(url)
        if (res.status !== 200) failed += 1
      } catch {
        failed += 1
      }
    }
  }
  await Promise.all(Array.from({ length: concurrency }, worker))
  const seconds = (performance.now() - started) / 1000
  return { rps: Math.round((total - failed) / seconds), failed, seconds: +seconds.toFixed(2) }
}

async function assetSizes() {
  const index = await requestRaw(STORE + '/')
  const html = (await requestRaw(STORE + '/')).headers['content-length']
  const body = index.bytes
  const text = await new Promise((resolve) => {
    http.get(STORE + '/', { agent }, (res) => {
      let data = ''
      res.setEncoding('utf8')
      res.on('data', (chunk) => { data += chunk })
      res.on('end', () => resolve(data))
    })
  })
  const assets = [...new Set([...text.matchAll(/\/assets\/[A-Za-z0-9._-]+\.(?:js|css)/g)].map((m) => m[0]))]
  let raw = 0
  let gz = 0
  for (const asset of assets) {
    const plain = await requestRaw(STORE + asset, { 'Accept-Encoding': 'identity' })
    raw += plain.bytes
    const compressed = await requestRaw(STORE + asset, { 'Accept-Encoding': 'gzip' })
    gz += compressed.bytes
  }
  return { assets: assets.length, rawBytes: raw, gzipBytes: gz, ratio: gz ? +(raw / gz).toFixed(2) : 0, htmlBytes: Number(html ?? body) }
}

async function pageMetrics() {
  let chromium
  try {
    ;({ chromium } = consoleRequire('playwright-core'))
  } catch {
    return { skipped: 'playwright-core 未安装（cd console && npm i -D playwright-core）' }
  }
  const fs = await import('node:fs')
  const candidates = [
    process.env.CHROME_PATH,
    'C:/Program Files/Google/Chrome/Application/chrome.exe',
    '/usr/bin/google-chrome',
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  ].filter(Boolean)
  const executablePath = candidates.find((candidate) => fs.existsSync(candidate))
  if (!executablePath) return { skipped: '找不到 Chrome（用 CHROME_PATH 指定）' }

  const browser = await chromium.launch({ executablePath, headless: true })
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 960 }, colorScheme: 'light' })
    const page = await context.newPage()
    await page.goto(STORE, { waitUntil: 'load' })
    const readTiming = () => page.evaluate(() => {
      const nav = performance.getEntriesByType('navigation')[0]
      const lcp = performance.getEntriesByType('largest-contentful-paint').at(-1)
      return {
        ttfb: Math.round(nav.responseStart),
        domContentLoaded: Math.round(nav.domContentLoadedEventEnd),
        load: Math.round(nav.loadEventEnd),
        lcp: lcp ? Math.round(lcp.startTime) : null,
        transferBytes: performance.getEntriesByType('resource').reduce((sum, item) => sum + (item.transferSize || 0), 0) + (nav.transferSize || 0),
      }
    })
    const cold = await readTiming()
    // 第二次访问：命中 immutable/micro-cache，只剩 HTML 与必要请求。
    await page.reload({ waitUntil: 'load' })
    const warm = await readTiming()
    await context.close()
    return { cold, warm, repeatRatio: warm.transferBytes ? +(cold.transferBytes / warm.transferBytes).toFixed(2) : null }
  } finally {
    await browser.close()
  }
}

async function main() {
  // 预热：首次请求包含连接建立与可能的缓存填充，不进样本。
  await measure(API + '/api/v1/products', 5)
  await measure(STORE + '/api/v1/products', 5)

  const result = {
    generatedAt: new Date().toISOString(),
    config: { rounds, concurrency },
    assets: await assetSizes(),
    api: {
      direct: await measure(API + '/api/v1/products'),
      cached: await measure(STORE + '/api/v1/products'),
      throughputDirect: await throughput(API + '/api/v1/products'),
      throughputCached: await throughput(STORE + '/api/v1/products'),
    },
    page: await pageMetrics(),
  }
  result.api.speedup = result.api.direct.p50 && result.api.cached.p50
    ? +(result.api.direct.p50 / result.api.cached.p50).toFixed(2)
    : null

  console.log(JSON.stringify(result, null, 2))
  if (jsonPath) {
    await mkdir(path.dirname(path.resolve(jsonPath)), { recursive: true })
    await writeFile(path.resolve(jsonPath), JSON.stringify(result, null, 2) + '\n', 'utf8')
  }
  agent.destroy()
}

main().catch((error) => {
  console.error(error)
  process.exit(2)
})
