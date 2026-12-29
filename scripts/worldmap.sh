#!/bin/sh
# Makes web/src/world.ts, the outlines of the countries for the map of the reports.
# Source: Natural Earth (public domain) in its ISO view, because the country
# databases use ISO codes, too. Kosovo (XK) has a code in those databases but
# not in ISO 3166, so it and Serbia come from another view of the same data.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
src=https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson
for view in iso tur; do curl -fsS -o "$work/$view.json" "$src/ne_10m_admin_0_countries_$view.geojson" & done
wait
cat >"$work/make.mjs" <<'JS'
import { readFileSync, writeFileSync } from 'node:fs'
import mapshaper from 'mapshaper'
const read = (f) => JSON.parse(readFileSync(f, 'utf8')).features.map((x) => ({ type: 'Feature', properties: { c: x.properties.ISO_A2_EH }, geometry: x.geometry }))
const split = ['RS', 'XK']
const features = [...read('iso.json').filter((x) => !split.includes(x.properties.c)), ...read('tur.json').filter((x) => split.includes(x.properties.c))].filter((x) => /^[A-Z]{2}$/.test(x.properties.c) && x.properties.c !== 'AQ')
const out = await mapshaper.applyCommands(
  '-i in.json -dissolve2 c -proj +proj=natearth -simplify weighted 5% keep-shapes -clean -affine scale=0.0000588 -o out.json format=geojson precision=0.0001',
  { 'in.json': JSON.stringify({ type: 'FeatureCollection', features }) },
)
const shapes = JSON.parse(out['out.json']).features.filter((s) => s.geometry)
let box = [1e9, 1e9, -1e9, -1e9]
const area = (r) => Math.abs(r.slice(1).reduce((n, [x, y], i) => n + r[i][0] * y - x * r[i][1], 0) / 2)
// Specks would double the size of the file; the largest part of a country always stays.
const rings = (g) => {
  const all = (g.type === 'Polygon' ? [g.coordinates] : g.coordinates).flat().sort((a, b) => area(b) - area(a))
  return all.filter((r, i) => !i || area(r) > 0.6)
}
for (const s of shapes) for (const r of rings(s.geometry)) for (const [x, y] of r) box = [Math.min(box[0], x), Math.min(box[1], -y), Math.max(box[2], x), Math.max(box[3], -y)]
const n = (v) => String(Math.round(v * 10) / 10).replace(/^(-?)0\./, '$1.')
const lines = shapes
  .map((s) => {
    const d = rings(s.geometry).map((r) => {
      let [px, py] = [0, 0]
      return r.slice(0, -1).map(([x, y], i) => {
        const [qx, qy] = [Math.round((x - box[0]) * 10) / 10, Math.round((-y - box[1]) * 10) / 10]
        const [dx, dy] = [qx - px, qy - py]
        ;[px, py] = [qx, qy]
        if (!i) return `M${n(qx)} ${n(qy)}l`
        return Math.abs(dx) < 0.05 && Math.abs(dy) < 0.05 ? '' : `${n(dx)} ${n(dy)}`
      }).filter(Boolean).join(' ').replace(/l /g, 'l').replace(/ -/g, '-').replace(/l$/, 'l.1 0 0 .1') + 'z' // a country of one point stays visible
    }).join('')
    return `  ${s.properties.c}: '${d}',`
  })
  .sort()
writeFileSync('world.ts', `// Made by scripts/worldmap.sh from Natural Earth, public domain.\n// Outlines of the countries by ISO code, drawn in a field of the given size.\nexport const size = [${Math.ceil(box[2] - box[0])}, ${Math.ceil(box[3] - box[1])}] as const\nexport const world: Record<string, string> = {\n${lines.join('\n')}\n}\n`)
console.log(shapes.length, 'countries', box)
JS
(cd "$work" && MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W 2>/dev/null || pwd):/w" -w /w node:24-alpine sh -c 'npm i --silent --no-save --ignore-scripts mapshaper@0.8.38 && node --max-old-space-size=4000 make.mjs')
cp "$work/world.ts" web/src/world.ts
wc -c web/src/world.ts
