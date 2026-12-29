<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import PageHead from '../components/PageHead.vue'
import ReportView, { type Part } from '../components/ReportView.vue'
import { t } from '../i18n'

const route = useRoute()
const part = computed(() => (route.params.tab || 'overview') as Part)
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Report for all stations')" />
    <ReportView base="/report" :part="part" />
  </div>
</template>
