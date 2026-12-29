<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { onMounted, ref } from 'vue'
import { get } from '../api'
import { when } from '../format'
import { t } from '../i18n'
import { useAction } from '../ui'

interface Entry {
  id: number
  at: string
  actor: string
  action: string
  target: string
  detail: Record<string, unknown>
}
const list = ref<Entry[]>([])
const end = ref(false)
const { busy, error, run } = useAction()
const more = () =>
  run(async () => {
    const last = list.value.at(-1)
    const l = await get<Entry[]>('/audit' + (last ? `?before=${last.id}` : ''))
    list.value.push(...l)
    end.value = l.length < 100
  })
onMounted(more)

const names = (): Record<string, string> => ({
  setup: t('Server set up'),
  login: t('Signed in'),
  wrong_code: t('Wrong second factor after the right password'),
  password_changed: t('Password changed'),
  totp_enabled: t('Two-factor sign-in turned on'),
  totp_disabled: t('Two-factor sign-in turned off'),
  recovery_renewed: t('New recovery codes made'),
  user_created: t('User added'),
  user_updated: t('User changed'),
  user_deleted: t('User deleted'),
  api_key_created: t('API key made'),
  api_key_deleted: t('API key deleted'),
  station_created: t('Station added'),
  station_updated: t('Station changed'),
  station_quota: t('Station limits changed'),
  station_deleted: t('Station deleted'),
  source_password_reset: t('Encoder password changed'),
  mount_created: t('Mount added'),
  mount_updated: t('Mount changed'),
  mount_deleted: t('Mount deleted'),
  backup_file_uploaded: t('Backup file uploaded'),
  backup_file_deleted: t('Backup file deleted'),
  logo_uploaded: t('Logo uploaded'),
  logo_deleted: t('Logo removed'),
  source_disconnected: t('Encoder disconnected'),
  listener_disconnected: t('Listener disconnected'),
  listener_ips_viewed: t('IP addresses of listeners viewed'),
  access_log_viewed: t('Access log searched'),
  access_log_deleted: t('Access log records deleted'),
  archive_verified: t('5651 archive checked'),
  archive_exported: t('5651 records exported'),
  settings_changed: t('Settings changed'),
  password_reset: t('Password reset on the server'),
  station_page: t('Public page changed'),
  recording_settings: t('Recording settings changed'),
  recording_changed: t('Recording changed'),
  recording_deleted: t('Recording deleted'),
  srt_created: t('SRT address made'),
  srt_deleted: t('SRT switched off'),
  video_target_added: t('Platform added'),
  video_target_changed: t('Platform changed'),
  video_target_deleted: t('Platform removed'),
  backup_requested: t('Backup started by hand'),
  backup_downloaded: t('Backup downloaded'),
  backup_deleted: t('Backup deleted'),
  engine_update_scheduled: t('Engine update scheduled'),
  ip_blocked: t('Address blocked'),
  ip_unblocked: t('Block removed'),
})
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Activity log')" />
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <section class="card scroll">
      <table>
        <thead><tr><th>{{ t('Time') }}</th><th>{{ t('Who') }}</th><th>{{ t('What') }}</th><th>{{ t('Details') }}</th></tr></thead>
        <tbody>
          <tr v-for="e in list" :key="e.id">
            <td class="time">{{ when(e.at, 'medium') }}</td>
            <td>{{ e.actor }}</td>
            <td>{{ names()[e.action] ?? e.action }}<br v-if="e.target" /><small>{{ e.target }}</small></td>
            <td>
              <details v-if="Object.keys(e.detail ?? {}).length"><summary>{{ String(e.detail.reason || t('Show')) }}</summary><pre>{{ JSON.stringify(e.detail, null, 2) }}</pre></details>
            </td>
          </tr>
        </tbody>
      </table>
      <button v-if="!end" :disabled="busy" @click="more">{{ t('Show older') }}</button>
    </section>
  </div>
</template>

<style scoped>
.time {
  white-space: nowrap;
}
pre {
  font-size: 0.82rem;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  margin: 0.4rem 0 0;
}
summary {
  cursor: pointer;
}
</style>
