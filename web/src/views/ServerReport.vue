<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import ReportView from '../components/ReportView.vue'
import { t } from '../i18n'
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Report for all stations')" />
    <ReportView base="/report" />
  </div>
</template>
