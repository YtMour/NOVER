/**
 * 视觉冒烟（v0.10.15）
 *
 * 目的：在真实浏览器里跑一遍关键界面，抓住“肉眼能看出但构建抓不到”的问题：
 *   - 按钮掉回浏览器默认样式（buttonface）
 *   - 页面横向溢出（390px / 1024px 尤其常见）
 *   - 运行时异常与 console error
 *   - 文案里漏出 undefined / NaN / Invalid Date
 *   - 控件视觉高度低于 28px（WCAG 2.2 AA 下限 24px，本项目卡 28px）
 *
 * 用 playwright-core + 本机 Chrome，不下载浏览器二进制。默认只做断言，
 * `--screenshots` 时把每个组合存成 PNG 便于人工比对。
 *
 * 用法：
 *   node scripts/qa/visual-smoke.mjs                     # 默认 http://localhost:45173 / 46173
 *   node scripts/qa/visual-smoke.mjs --screenshots       # 额外输出截图到 tmp/visual-smoke
 *   node scripts/qa/visual-smoke.mjs --only=console      # 只跑后台
 *   CHROME_PATH="C:\\...\\chrome.exe" node scripts/qa/visual-smoke.mjs
 */
import { mkdir, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const consoleRequire = createRequire(path.resolve('console/package.json'))
const { chromium } = consoleRequire('playwright-core')

const args = process.argv.slice(2)
const wantShots = args.includes('--screenshots')
const only = (args.find((item) => item.startsWith('--only=')) ?? '').slice(7)

const WEB = process.env.NOVER_WEB_URL ?? 'http://127.0.0.1:45173'
const CONSOLE = process.env.NOVER_CONSOLE_URL ?? 'http://127.0.0.1:46173/ops-7f3c'
const OPERATOR_TOKEN = process.env.NOVER_OPERATOR_TOKEN ?? ''
const OUT = path.resolve('tmp/visual-smoke')

const WIDTHS = [
  { name: 'desktop', width: 1440, height: 960 },
  { name: 'laptop', width: 1024, height: 800 },
  { name: 'mobile', width: 390, height: 844 },
]

const WEB_VIEWS = [
  { name: 'home', path: '/' },
  { name: 'product', path: '/products/7f047141-daf3-b664-5f3a-0ab62084d151' },
  { name: 'join', path: '/join' },
]

const CONSOLE_VIEWS = ['overview', 'products', 'codes', 'webhooks', 'audit', 'settings', 'account', 'members', 'support', 'downloads', 'applications']

/** 每个页面跑完后在浏览器里求值：把“看起来坏了”的信号一次性收齐。 */
function auditPage() {
  const uaButtons = [...document.querySelectorAll('button')]
    .filter((el) => el.offsetParent !== null && getComputedStyle(el).backgroundColor === 'buttonface')
    .map((el) => (el.textContent ?? '').trim().slice(0, 30))

  const badText = /\b(undefined|NaN|Invalid Date)\b/
  const leaks = []
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  let node = walker.nextNode()
  while (node) {
    if (badText.test(node.nodeValue ?? '')) leaks.push((node.nodeValue ?? '').trim().slice(0, 60))
    node = walker.nextNode()
  }

  const smallTargets = [...document.querySelectorAll('button, a.button, .icon-button, input[type=submit]')]
    .filter((el) => el.offsetParent !== null)
    .map((el) => ({ el, rect: el.getBoundingClientRect() }))
    // WCAG 2.2 AA 目标尺寸下限 24px；本项目要求文字类按钮视觉高度 ≥28px，
    // 并用伪元素把命中区扩到 40px，所以这里按 28px 卡线。
    .filter(({ rect }) => rect.height > 0 && rect.height < 28)
    .map(({ el, rect }) => `${(el.textContent ?? el.getAttribute('aria-label') ?? '').trim().slice(0, 20)}=${Math.round(rect.height)}px`)

  return {
    uaButtons,
    leaks: leaks.slice(0, 5),
    smallTargets: smallTargets.slice(0, 5),
    overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  }
}

function findChrome() {
  if (process.env.CHROME_PATH) return process.env.CHROME_PATH
  const candidates = [
    'C:/Program Files/Google/Chrome/Application/chrome.exe',
    'C:/Program Files (x86)/Google/Chrome/Application/chrome.exe',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  ]
  return candidates.find((candidate) => {
    try {
      return require('node:fs').existsSync(candidate)
    } catch {
      return false
    }
  })
}

const failures = []
const results = []

async function audit(page, label, { scheme, width }) {
  const consoleErrors = []
  const onConsole = (message) => {
    if (message.type() === 'error') consoleErrors.push(message.text().slice(0, 160))
  }
  const onPageError = (error) => consoleErrors.push(String(error).slice(0, 160))
  page.on('console', onConsole)
  page.on('pageerror', onPageError)

  await page.waitForLoadState('networkidle').catch(() => {})
  await page.waitForTimeout(400)

  const auditResult = await page.evaluate(auditPage)
  const problems = []
  if (auditResult.uaButtons.length) problems.push(`默认按钮样式: ${auditResult.uaButtons.join(', ')}`)
  if (auditResult.overflow) problems.push(`横向溢出 ${auditResult.scrollWidth} > ${auditResult.innerWidth}`)
  if (auditResult.leaks.length) problems.push(`文案泄漏: ${auditResult.leaks.join(' | ')}`)
  if (auditResult.smallTargets.length) problems.push(`过小控件: ${auditResult.smallTargets.join(', ')}`)
  const realErrors = consoleErrors.filter((item) => !/favicon|404 \(Not Found\)/i.test(item))
  if (realErrors.length) problems.push(`console 错误: ${realErrors.slice(0, 3).join(' | ')}`)

  const entry = { label, scheme, width, problems, audit: auditResult }
  results.push(entry)
  if (problems.length) failures.push({ label, problems })

  if (wantShots) {
    const file = path.join(OUT, `${label}-${scheme}-${width}.png`)
    await page.screenshot({ path: file, fullPage: false })
  }

  page.off('console', onConsole)
  page.off('pageerror', onPageError)
}

async function main() {
  const executablePath = findChrome()
  if (!executablePath) {
    console.error('找不到 Chrome，请用 CHROME_PATH 指定可执行文件。')
    process.exit(2)
  }
  if (wantShots) await mkdir(OUT, { recursive: true })

  const browser = await chromium.launch({ executablePath, headless: true })

  try {
    if (only !== 'console') {
      for (const scheme of ['light', 'dark']) {
        for (const viewport of WIDTHS) {
          const context = await browser.newContext({
            viewport: { width: viewport.width, height: viewport.height },
            colorScheme: scheme,
            reducedMotion: 'reduce',
          })
          const page = await context.newPage()
          for (const view of WEB_VIEWS) {
            await page.goto(WEB + view.path, { waitUntil: 'domcontentloaded' })
            await audit(page, `web-${view.name}`, { scheme, width: viewport.width })
          }
          await context.close()
        }
      }
    }

    if (only !== 'web') {
      for (const scheme of ['light', 'dark']) {
        for (const viewport of WIDTHS) {
          const context = await browser.newContext({
            viewport: { width: viewport.width, height: viewport.height },
            colorScheme: scheme,
            reducedMotion: 'reduce',
          })
          const page = await context.newPage()
          await page.goto(CONSOLE, { waitUntil: 'domcontentloaded' })
          if (OPERATOR_TOKEN) {
            await page.evaluate((token) => sessionStorage.setItem('nover.operatorToken', token), OPERATOR_TOKEN)
            await page.reload({ waitUntil: 'domcontentloaded' })
          }
          for (const view of CONSOLE_VIEWS) {
            await page.evaluate((next) => { window.location.hash = `#${next}` }, view)
            await page.waitForTimeout(500)
            await audit(page, `console-${view}`, { scheme, width: viewport.width })
          }
          await context.close()
        }
      }
    }
  } finally {
    await browser.close()
  }

  const summary = {
    checked: results.length,
    failed: failures.length,
    failures,
  }
  if (wantShots) {
    await writeFile(path.join(OUT, 'report.json'), JSON.stringify(summary, null, 2), 'utf8')
  }
  console.log(JSON.stringify(summary, null, 2))
  if (failures.length) process.exit(1)
}

main().catch((error) => {
  console.error(error)
  process.exit(2)
})
