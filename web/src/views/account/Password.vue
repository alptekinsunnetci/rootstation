<script setup lang="ts">
import { reactive } from 'vue'
import { api, session } from '../../api'
import { t } from '../../i18n'
import { useAction } from '../../ui'

const p = reactive({ current: '', new: '' })
const { busy, error, run } = useAction()
async function change() {
  if (await run(() => api('PUT', '/me/password', p), t('Password changed. Other devices were signed out and your API keys were deleted.'))) Object.assign(p, { current: '', new: '' })
}
</script>

<template>
  <form class="card split" @submit.prevent="change">
    <div class="about">
      <h2>{{ t('Change password') }}</h2>
      <p>{{ t('Your other devices are then signed out and your API keys are deleted.') }}</p>
    </div>
    <div class="stack fields">
      <input type="email" :value="session.user?.email" autocomplete="username" hidden />
      <label class="field">{{ t('Current password') }}<input v-model="p.current" type="password" required autocomplete="current-password" /></label>
      <label class="field">{{ t('New password') }}<input v-model="p.new" type="password" required minlength="10" autocomplete="new-password" /><small>{{ t('At least 10 characters.') }}</small></label>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <div><button class="primary" :disabled="busy">{{ t('Change password') }}</button></div>
    </div>
  </form>
</template>
