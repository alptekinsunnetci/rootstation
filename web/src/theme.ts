import { computed, ref } from 'vue'
import { t } from './i18n'

/** The colours follow the device unless the person chooses otherwise. */
export type Theme = 'auto' | 'light' | 'dark'

export const themes = computed<[Theme, string][]>(() => [
  ['auto', t('Automatic')],
  ['light', t('Light')],
  ['dark', t('Dark')],
])

function initial(): Theme {
  try {
    const v = localStorage.getItem('theme')
    if (v === 'light' || v === 'dark') return v
  } catch {
    /* storage may be blocked */
  }
  return 'auto'
}

export const theme = ref<Theme>(initial())

function show() {
  if (theme.value === 'auto') delete document.documentElement.dataset.theme
  else document.documentElement.dataset.theme = theme.value
}
show()

export function setTheme(v: Theme) {
  theme.value = v
  show()
  try {
    localStorage.setItem('theme', v)
  } catch {
    /* only for this visit then */
  }
}
