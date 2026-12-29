import { ref } from 'vue'
import type { Station } from '../types'

/** The last known list, so that it is there at once when another station is opened. */
export const known = ref<Station[]>([])
