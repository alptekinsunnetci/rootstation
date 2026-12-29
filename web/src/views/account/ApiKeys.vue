<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { api, get } from '../../api'
import Copy from '../../components/Copy.vue'
import { when } from '../../format'
import { t } from '../../i18n'
import { ask, useAction } from '../../ui'

interface Key {
  id: number
  name: string
  last_used: string | null
  expires_at: string | null
}
const keys = ref<Key[]>()
const k = reactive({ name: '', days: 365 })
const made = ref('')
const { busy, error, run } = useAction()
const load = async () => (keys.value = await get<Key[]>('/api-keys'))
onMounted(() => run(load))
const make = () =>
  run(async () => {
    made.value = (await api<{ key: string }>('POST', '/api-keys', k)).key
    k.name = ''
    await load()
  })
async function remove(x: Key) {
  if (!(await ask(t('Delete {0}?', x.name), t('Programs that use this key lose access at once.'), t('Delete key')))) return
  await run(async () => {
    await api('DELETE', `/api-keys/${x.id}`)
    await load()
  })
}
</script>

<template>
  <form class="card split" @submit.prevent="make">
    <div class="about">
      <h2>{{ t('New API key') }}</h2>
      <p>{{ t('For your own programs. A key has the same rights as your account, except for the 5651 archive.') }}</p>
    </div>
    <div class="stack fields">
      <label class="field">{{ t('Name') }}<input v-model="k.name" required maxlength="100" /></label>
      <label class="field"
        >{{ t('Valid for') }}
        <select v-model="k.days">
          <option :value="30">{{ t('{0} days', 30) }}</option>
          <option :value="365">{{ t('1 year') }}</option>
          <option :value="0">{{ t('No end') }}</option>
        </select></label
      >
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <div><button class="primary" :disabled="busy">{{ t('Make API key') }}</button></div>
      <div v-if="made" class="note"><p>{{ t('Copy the key now; it is not shown again.') }}</p><Copy :text="made" /></div>
    </div>
  </form>

  <section v-if="keys" class="card scroll">
    <h2>{{ t('API keys') }}</h2>
    <table v-if="keys.length" class="fold">
      <thead>
        <tr><th>{{ t('Name') }}</th><th>{{ t('Last used') }}</th><th>{{ t('Valid until') }}</th><th></th></tr>
      </thead>
      <tbody>
        <tr v-for="x in keys" :key="x.id">
          <td>{{ x.name }}</td>
          <td :data-l="t('Last used')">{{ x.last_used ? when(x.last_used) : t('Never used') }}</td>
          <td :data-l="t('Valid until')">{{ x.expires_at ? when(x.expires_at) : t('No end') }}</td>
          <td class="actions"><button class="plain danger" :disabled="busy" @click="remove(x)">{{ t('Delete') }}</button></td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">{{ t('You have no API keys.') }}</p>
  </section>
</template>
