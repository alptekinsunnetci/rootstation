import { expect, test } from 'vitest'
import { bounds, shade, steps } from '../src/map'
import { size, world } from '../src/world'

test('the size of a country', () => {
  expect(bounds('M10 20l5 0 0 .5-6-1.5z')).toEqual([9, 19, 6, 1.5])
  expect(bounds('M3 4z')).toEqual([0, 0, 0, 0])
})

test('every country is inside the map', () => {
  expect(Object.keys(world).length).toBeGreaterThan(240)
  for (const [code, path] of Object.entries(world)) {
    const [x, y, w, h] = bounds(path)
    expect(x > -0.01 && y > -0.01 && x + w <= size[0] && y + h <= size[1] && x + y > 0, code).toBe(true)
  }
})

test('groups begin at round numbers and hold every value', () => {
  expect(steps([])).toEqual([])
  expect(steps([0])).toEqual([])
  expect(steps([4])).toEqual([2])
  expect(steps([1, 2, 3])).toEqual([1, 2])
  expect(steps([12, 80_000])).toEqual([10, 100, 1000, 5000, 50_000])
  expect(steps([0.3, 7])).toEqual([0.2, 0.5, 1, 2, 5])
  for (const v of [[1, 1e6], [10, 11], [999, 1000], [0.04, 1234.5]]) {
    const s = steps(v)
    expect(s[0]).toBeLessThanOrEqual(v[0]!)
    expect(s.at(-1)).toBeLessThanOrEqual(v[1]!)
    expect([...new Set(s)].sort((a, b) => a - b)).toEqual(s)
    expect(s.length).toBeLessThanOrEqual(5)
  }
})

test('colours use the whole scale', () => {
  expect(shade(0, 1)).toBe(2)
  expect([0, 1].map((i) => shade(i, 2))).toEqual([0, 4])
  expect([0, 1, 2, 3, 4].map((i) => shade(i, 5))).toEqual([0, 1, 2, 3, 4])
})
