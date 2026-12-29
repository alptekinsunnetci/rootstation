<script setup lang="ts">
import { useRoute, useRouter } from 'vue-router'
import { api, errorText, inside, session } from '../api'
import TwoFactor from '../components/TwoFactor.vue'
import { t } from '../i18n'
import { toast } from '../ui'

const route = useRoute()
const router = useRouter()
async function leave() {
  try {
    await api('POST', '/logout')
    session.user = null
  } catch (e) {
    if (session.user) toast(errorText(e), true)
  }
}
</script>

<template>
  <div class="page">
    <main class="card stack">
      <h1>{{ t('Two-factor sign-in') }}</h1>
      <p v-if="!session.user?.totp_enabled">{{ t('The administrator of this server requires a second step when you sign in. Set it up now; it takes a minute.') }}</p>
      <TwoFactor />
      <div v-if="session.user?.totp_enabled"><button class="primary" @click="router.replace(inside(route.query.to))">{{ t('I have saved the codes, continue') }}</button></div>
      <footer v-else><button class="plain" @click="leave">{{ t('Sign out') }}</button></footer>
    </main>
  </div>
</template>

<style scoped>
.page {
  min-height: 100dvh;
  display: grid;
  place-items: center;
  padding: 16px;
  background: var(--chrome);
}
.card {
  width: min(31rem, 100%);
  padding: 32px 36px 24px;
  border-radius: 8px;
  box-shadow: var(--shadow-16);
}
h1 {
  font-size: 1.71rem;
}
</style>
