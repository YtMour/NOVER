import fs from 'node:fs'
import path from 'node:path'

const root = path.resolve(import.meta.dirname, '..')
const srcDir = path.join(root, 'src')
const css = fs.readFileSync(path.join(srcDir, 'styles.css'), 'utf8')

const allClasses = new Set()
for (const match of css.matchAll(/\.([a-zA-Z][\w-]*)/g)) allClasses.add(match[1])

const standaloneClasses = new Set()
for (const match of css.matchAll(/\.([a-zA-Z][\w-]*)\s*(?=[,{])/g)) standaloneClasses.add(match[1])

function walk(dir, files = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) walk(full, files)
    else if (entry.name.endsWith('.tsx')) files.push(full)
  }
  return files
}

const used = new Map()
for (const file of walk(srcDir)) {
  const source = fs.readFileSync(file, 'utf8')
  for (const match of source.matchAll(/className="([^"]*)"/g)) {
    for (const token of match[1].split(/\s+/)) {
      if (!/^[a-zA-Z][\w-]*$/.test(token)) continue
      if (!used.has(token)) used.set(token, new Set())
      used.get(token).add(path.relative(root, file))
    }
  }
}

const missing = []
const missingBase = []
for (const [token, files] of used) {
  if (!allClasses.has(token)) missing.push({ token, files: [...files] })
  const expectsBase = ['ghost-button', 'primary-button', 'secondary-button', 'danger-button', 'link-button', 'submit-button'].includes(token)
  if (expectsBase && !standaloneClasses.has(token)) missingBase.push({ token, files: [...files] })
}

const dynamicPrefixes = ['is-', 'has-']
const filtered = missing.filter((item) => !dynamicPrefixes.some((prefix) => item.token.startsWith(prefix)))

if (filtered.length || missingBase.length) {
  for (const item of filtered) console.error(`missing CSS class .${item.token} (${item.files.join(', ')})`)
  for (const item of missingBase) console.error(`button class .${item.token} has no standalone rule (${item.files.join(', ')})`)
  process.exit(1)
}

console.log(`class check passed: ${used.size} classes used, ${allClasses.size} selectors defined`)
