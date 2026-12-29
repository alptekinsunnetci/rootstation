import { readdirSync, readFileSync } from 'node:fs'
import { expect, test } from 'vitest'
import { tr } from '../src/tr'

const files = readdirSync('src', { recursive: true, encoding: 'utf8' }).filter((f) => /\.(vue|ts)$/.test(f) && !f.endsWith('tr.ts'))
const used = new Set<string>()
for (const f of files) {
  for (const m of readFileSync('src/' + f, 'utf8').matchAll(/\bt\(\s*'((?:[^'\\]|\\.)*)'/g)) used.add(m[1]!)
}

test('every text has a Turkish translation', () => {
  expect([...used].filter((k) => !(k in tr))).toEqual([])
})
test('no translation is left over', () => {
  expect(Object.keys(tr).filter((k) => !used.has(k))).toEqual([])
})
test('placeholders agree', () => {
  const marks = (s: string) => (s.match(/\{\d\}/g) ?? []).sort().join()
  expect(Object.entries(tr).filter(([k, v]) => marks(k) !== marks(v))).toEqual([])
})
