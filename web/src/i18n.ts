import { ref, watchEffect } from 'vue'
import { tr } from './tr'

// English texts are the keys. To add a language, translate tr.ts and list it here.
const catalogs: Record<string, Record<string, string>> = { en: {}, tr }

export const languages = { tr: 'Türkçe', en: 'English' }

function initial(): string {
  try {
    const l = localStorage.getItem('lang')
    if (l && l in catalogs) return l
  } catch {
    /* storage may be blocked */
  }
  return navigator.language.startsWith('tr') || !navigator.language ? 'tr' : 'en'
}

export const lang = ref(initial())

export function setLang(l: string) {
  lang.value = l
  try {
    localStorage.setItem('lang', l)
  } catch {
    /* only for this visit then */
  }
}

watchEffect(() => (document.documentElement.lang = lang.value))

/** t translates text and replaces {0}, {1}, ... */
export function t(text: string, ...args: (string | number)[]): string {
  const s = catalogs[lang.value]?.[text] ?? text
  return s.replace(/\{(\d)\}/g, (_, i) => String(args[Number(i)] ?? ''))
}
