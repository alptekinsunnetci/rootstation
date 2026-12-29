import { expect, test, vi } from 'vitest'

vi.stubGlobal('document', { documentElement: {}, createElement: () => ({}) })
const { setLang } = await import('../src/i18n')
const { explain } = await import('../src/messages')

test('messages of the server are translated', () => {
  setLang('tr')
  expect(explain('alias "radyo1" is already used by station radyo1')).toContain('radyo1 kısa mount')
  expect(explain('mount a/b: invalid alias "x/y"\nalias "z" is already used by mount c/d')).toContain('x/y')
  expect(explain('archive: more than 500000 records match, choose a shorter time')).toContain('500000')
  expect(explain('records: damaged: block 3 is damaged')).toBe('kayıtlar: 3 numaralı blok hasarlı')
  expect(explain('something else')).toBe('something else')
})
