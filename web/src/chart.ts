export interface Point {
  time: number
  value: number
  peak?: number
}

/** niceMax rounds up to 1, 2, 4, 5, 6, 8 or 10 times a power of ten. */
export function niceMax(v: number): number {
  const p = 10 ** Math.floor(Math.log10(v))
  for (const f of [1, 2, 4, 5, 6, 8, 10]) if (v <= f * p) return f * p
  return 10 * p
}

/** segments splits a line where data is missing instead of drawing across the gap. */
export function segments(points: Point[], step: number): Point[][] {
  const out: Point[][] = []
  for (const p of points) {
    const last = out.at(-1)
    if (last && p.time - last.at(-1)!.time <= step * 1.5) last.push(p)
    else out.push([p])
  }
  return out
}
