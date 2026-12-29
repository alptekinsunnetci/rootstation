import { onMounted, onUnmounted, reactive, ref } from 'vue'
import { errorText } from './api'

/** Short messages at the edge of the screen. */
export const toasts = reactive<{ id: number; text: string; bad: boolean }[]>([])
let next = 1

export function toast(text: string, bad = false) {
  const id = next++
  toasts.push({ id, text, bad })
  setTimeout(() => {
    const i = toasts.findIndex((x) => x.id === id)
    if (i >= 0) toasts.splice(i, 1)
  }, bad ? 9000 : 4000)
}

/** useAction runs one request at a time and keeps its error for the form. */
export function useAction() {
  const busy = ref(false)
  const error = ref('')
  let gone = false
  onUnmounted(() => (gone = true))
  async function run(f: () => Promise<unknown>, done?: string): Promise<boolean> {
    if (busy.value) return false
    busy.value = true
    error.value = ''
    try {
      await f()
      if (done) toast(done)
      return true
    } catch (e) {
      error.value = errorText(e)
      if (gone && done) toast(error.value, true) // nobody sees the form any more
      return false
    } finally {
      busy.value = false
    }
  }
  return { busy, error, run }
}

/**
 * usePoll repeats f while the component and the browser tab are visible. A new
 * run cancels the one before it, whose older answer could otherwise come last.
 */
export function usePoll(f: (signal: AbortSignal) => Promise<unknown>, ms: number) {
  const error = ref('')
  let timer = 0
  let current = new AbortController()
  async function tick() {
    clearTimeout(timer)
    current.abort()
    const { signal } = (current = new AbortController())
    if (!document.hidden) {
      try {
        await f(signal)
        if (!signal.aborted) error.value = ''
      } catch (e) {
        if (!signal.aborted) error.value = errorText(e)
      }
    }
    if (!signal.aborted) timer = window.setTimeout(tick, ms)
  }
  const visible = () => !document.hidden && tick()
  onMounted(() => {
    tick()
    document.addEventListener('visibilitychange', visible)
  })
  onUnmounted(() => {
    current.abort()
    clearTimeout(timer)
    document.removeEventListener('visibilitychange', visible)
  })
  return { error, refresh: tick }
}

/** ask shows the confirmation dialog of App.vue. */
export const question = reactive({ open: false, title: '', text: '', action: '', answer: (_: boolean) => {} })

export function ask(title: string, text: string, action: string): Promise<boolean> {
  return new Promise((resolve) => {
    Object.assign(question, {
      open: true,
      title,
      text,
      action,
      answer: (v: boolean) => {
        question.open = false
        resolve(v)
      },
    })
  })
}
