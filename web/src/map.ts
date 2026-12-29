export type Box = [x: number, y: number, width: number, height: number]

/** bounds measures the largest part of a country; paths come from world.ts, which writes it first. */
export function bounds(path: string): Box {
  const part = /^M([^l]*)l([^z]*)z/.exec(path)
  if (!part) return [0, 0, 0, 0]
  const numbers = (s: string) => (s.match(/-?\d*\.?\d+/g) ?? []).map(Number)
  let [x = 0, y = 0] = numbers(part[1]!)
  let [l, t, r, b] = [x, y, x, y]
  const d = numbers(part[2]!)
  for (let i = 0; i + 1 < d.length; i += 2) {
    x += d[i]!
    y += d[i + 1]!
    ;[l, t, r, b] = [Math.min(l, x), Math.min(t, y), Math.max(r, x), Math.max(b, y)]
  }
  return [l, t, r - l, b - t]
}

/**
 * steps divides values into up to five groups and returns where each begins.
 * The limits are round numbers that grow by multiples, because usually one
 * country has far more listeners than all the others.
 */
export function steps(values: number[], count = 5): number[] {
  const v = values.filter((x) => x > 0)
  if (!v.length) return []
  const min = Math.min(...v)
  const max = Math.max(...v)
  const round: number[] = []
  for (let p = 10 ** Math.floor(Math.log10(min)); p <= max; p *= 10) for (const f of [1, 2, 5]) if (f * p <= max) round.push(Number((f * p).toPrecision(1)))
  const start = round.filter((x) => x <= min).at(-1) ?? min
  const rest = round.filter((x) => x > min)
  const n = Math.min(count - 1, rest.length)
  return [start, ...Array.from({ length: n }, (_, i) => rest[Math.round(((i + 1) * rest.length) / n) - 1]!)]
}

/** shade picks one of five colours. A few groups are spread over the scale. */
export const shade = (group: number, groups: number) => (groups < 2 ? 2 : Math.round((group * 4) / (groups - 1)))
