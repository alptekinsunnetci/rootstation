<script setup lang="ts">
import { computed, type Component } from 'vue'
import { useRoute } from 'vue-router'
import { isAdmin, session } from '../api'
import Avatar from '../components/Avatar.vue'
import PageHead from '../components/PageHead.vue'
import { t } from '../i18n'
import ApiKeys from './account/ApiKeys.vue'
import General from './account/General.vue'
import Password from './account/Password.vue'
import TwoFactor from './account/TwoFactor.vue'

const route = useRoute()
const views: Record<string, Component> = { password: Password, 'two-factor': TwoFactor, 'api-keys': ApiKeys }
const view = computed(() => views[String(route.params.tab)] ?? General)
</script>

<template>
  <div v-if="session.user" class="stack">
    <PageHead :title="session.user.name || session.user.email" :text="session.user.name ? session.user.email : undefined">
      <template #picture><Avatar :name="session.user.name || session.user.email" round :size="44" /></template>
      <span class="badge">{{ isAdmin() ? t('Administrator') : t('Station owner') }}</span>
    </PageHead>
    <component :is="view" />
  </div>
</template>
