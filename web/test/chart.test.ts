import { expect, test } from 'vitest'
import { niceMax, segments } from '../src/chart'

test('axis ends on a round number', () => {
  expect([1, 3, 7, 12, 41, 555, 1000, 9999].map(niceMax)).toEqual([1, 4, 8, 20, 50, 600, 1000, 10000])
})
test('a gap in the data is not drawn over', () => {
  const p = (time: number) => ({ time, value: 1 })
  expect(segments([p(0), p(60), p(120), p(300), p(360)], 60).map((s) => s.length)).toEqual([3, 2])
  expect(segments([], 60)).toEqual([])
})
