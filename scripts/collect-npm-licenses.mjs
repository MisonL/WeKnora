#!/usr/bin/env node
// Collect and check the production npm dependency licenses.
//
// Usage:
//   node scripts/collect-npm-licenses.mjs --check
//   node scripts/collect-npm-licenses.mjs --out licenses/npm
//
// The collector uses a pinned license-checker release through npx so the check
// does not depend on a developer's global tools. It fails closed on unknown,
// empty, GPL, or AGPL licenses. SPDX "OR" expressions may select any allowed
// branch (jszip's MIT option is chosen over GPL-3.0-or-later).
import { spawnSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const scriptDir = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(scriptDir, '..')
const frontendDir = join(repoRoot, 'frontend')
const allowlistPath = join(repoRoot, 'licenses', 'npm-allowlist.txt')

let outDir = ''
for (let i = 2; i < process.argv.length; i++) {
  if (process.argv[i] === '--out') {
    outDir = resolve(repoRoot, process.argv[++i] || '')
  } else if (process.argv[i] === '--check') {
    // default
  } else {
    console.error(`unknown argument: ${process.argv[i]}`)
    process.exit(2)
  }
}

const allow = new Set(
  readFileSync(allowlistPath, 'utf8')
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith('#')),
)

function tokenize(expr) {
  return expr
    .replace(/\(/g, ' ( ')
    .replace(/\)/g, ' ) ')
    .trim()
    .split(/\s+/)
    .filter(Boolean)
}

function parse(tokens) {
  let pos = 0
  function parsePrimary() {
    const token = tokens[pos]
    if (!token) throw new Error('unexpected end of license expression')
    if (token === '(') {
      pos++
      const node = parseOr()
      if (tokens[pos] !== ')') throw new Error('missing closing parenthesis')
      pos++
      return node
    }
    if (token === ')' || token === 'AND' || token === 'OR') {
      throw new Error(`unexpected token ${token}`)
    }
    pos++
    let id = token
    if (tokens[pos] === 'WITH') {
      pos++
      const exception = tokens[pos]
      if (!exception) throw new Error('missing exception after WITH')
      pos++
      id = `${id} WITH ${exception}`
    }
    return { id }
  }
  function parseAnd() {
    let node = parsePrimary()
    while (tokens[pos] === 'AND') {
      pos++
      node = { op: 'AND', left: node, right: parsePrimary() }
    }
    return node
  }
  function parseOr() {
    let node = parseAnd()
    while (tokens[pos] === 'OR') {
      pos++
      node = { op: 'OR', left: node, right: parseAnd() }
    }
    return node
  }
  const tree = parseOr()
  if (pos !== tokens.length) throw new Error(`unexpected token ${tokens[pos]}`)
  return tree
}

function evaluate(node) {
  if (node.id) {
    const id = node.id.replace(/\*$/, '').trim()
    const base = id.split(/\s+WITH\s+/i)[0].trim()
    const ok = allow.has(id) || allow.has(base)
    return { ok, chosen: ok ? base : null }
  }
  if (node.op === 'OR') {
    const left = evaluate(node.left)
    if (left.ok) return left
    return evaluate(node.right)
  }
  const left = evaluate(node.left)
  const right = evaluate(node.right)
  return { ok: left.ok && right.ok, chosen: left.ok && right.ok ? `${left.chosen} AND ${right.chosen}` : null }
}

const result = spawnSync(
  'npx',
  ['--yes', 'license-checker-rseidelsohn@4.3.0', '--production', '--json', '--start', frontendDir],
  { encoding: 'utf8', maxBuffer: 128 * 1024 * 1024 },
)
if (result.status !== 0) {
  console.error(result.stderr || 'license-checker failed')
  process.exit(1)
}

let packages
try {
  packages = JSON.parse(result.stdout)
} catch (error) {
  console.error(`cannot parse license-checker output: ${error.message}`)
  process.exit(1)
}

const rootName = JSON.parse(readFileSync(join(frontendDir, 'package.json'), 'utf8')).name
const failures = []
const inventory = []
const seen = new Set()

for (const [key, info] of Object.entries(packages)) {
  const packageName = key.replace(/@[^@]+$/, '')
  if (packageName === rootName) continue
  if (seen.has(key)) continue
  seen.add(key)

  const licenseField = Array.isArray(info.licenses) ? info.licenses.join(' OR ') : (info.licenses || '')
  const expression = String(licenseField).trim()
  if (!expression || /^UNLICENSED$/i.test(expression) || /SEE LICENSE IN/i.test(expression)) {
    failures.push(`${key}: ${expression || 'missing license'}`)
    continue
  }

  let verdict
  try {
    verdict = evaluate(parse(tokenize(expression)))
  } catch (error) {
    failures.push(`${key}: cannot parse "${expression}" (${error.message})`)
    continue
  }
  if (!verdict.ok) {
    failures.push(`${key}: ${expression}`)
    continue
  }

  inventory.push(`${key}\t${expression}\t${verdict.chosen}`)
  if (outDir) {
    const target = join(outDir, key)
    mkdirSync(target, { recursive: true })
    if (info.licenseFile && existsSync(info.licenseFile)) {
      copyFileSync(info.licenseFile, join(target, 'LICENSE'))
    } else {
      writeFileSync(join(target, 'LICENSE.txt'), `License: ${expression}\nChosen: ${verdict.chosen}\n`)
    }
  }
}

console.log(`checked ${seen.size} npm packages; ${failures.length} failure(s)`)
console.log(inventory.sort().join('\n'))

if (failures.length > 0) {
  console.error('\nDisallowed or unknown npm licenses:')
  for (const failure of failures) console.error(`  ${failure}`)
  process.exit(1)
}
