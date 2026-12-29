<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api, get } from '../api'
import Copy from '../components/Copy.vue'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import PageHead from '../components/PageHead.vue'
import { bytes, duration, when } from '../format'
import { lang, t } from '../i18n'
import { explain } from '../messages'
import { useAction, usePoll } from '../ui'

interface Backup {
  id: number
  name: string
  scheduled: boolean
  state: 'waiting' | 'running' | 'ready' | 'failed'
  step: string
  created_at: string
  finished_at: string | null
  size: number
  error: string
  stored: boolean
  remote: '' | 'stored' | 'failed'
  remote_error: string
  remove: boolean
}
interface Settings {
  enabled: boolean
  weekly: boolean
  weekday: number
  time: string
  keep: number
  passphrase: string
  remote: { enabled: boolean; endpoint: string; region: string; bucket: string; folder: string; access_key: string; secret_key: string; keep: number }
}

const list = ref<{ backups: Backup[]; ready: boolean; free_bytes: number; service_online: boolean; next_at?: string }>()
const { error, refresh } = usePoll(async (signal) => (list.value = await get('/backups', signal)), 4000)
const busyNow = computed(() => list.value?.backups.find((b) => b.state === 'waiting' || b.state === 'running'))
const good = computed(() => list.value?.backups.filter((b) => b.state === 'ready') ?? [])
const failed = computed(() => list.value?.backups.find((b) => b.state === 'ready' || b.state === 'failed')?.state === 'failed')
const total = computed(() => good.value.reduce((n, b) => n + (b.stored ? b.size : 0), 0))
const states = computed<Record<string, string>>(() => ({
  waiting: t('Starts in a moment'),
  databases: t('Saving the databases'),
  files: t('Saving the files'),
  packing: t('Packing and encrypting'),
  checking: t('Checking the result'),
  sending: t('Sending to the storage'),
}))

// Settings
const s = ref<Settings>()
let saved = ''
const show = ref(false)
const load = async () => {
  s.value = (await get<{ backup: Settings }>('/settings')).backup
  saved = s.value.passphrase
  show.value = false
}
const { error: loadError, run: runLoad } = useAction()
onMounted(() => runLoad(load))
const weekdays = computed(() => {
  const f = new Intl.DateTimeFormat(lang.value, { weekday: 'long', timeZone: 'UTC' })
  return [1, 2, 3, 4, 5, 6, 0].map((n) => ({ n, name: f.format(new Date(Date.UTC(2023, 0, 1 + n))) })) // the first was a Sunday
})
function invent() {
  const letters = 'abcdefghjkmnpqrstuvwxyz23456789' // none that look alike
  const pick = () => {
    for (;;) {
      const n = crypto.getRandomValues(new Uint8Array(1))[0]!
      if (n < 256 - (256 % letters.length)) return letters[n % letters.length]
    }
  }
  s.value!.passphrase = Array.from({ length: 5 }, () => Array.from({ length: 5 }, pick).join('')).join('-')
  show.value = true
}
function save() {
  const v = s.value!
  const put = async (password: string) => {
    await api('PUT', '/settings/backup', { value: v, password })
    await load()
    await refresh()
  }
  confirm(t('Save the settings of the backups?'), v.passphrase !== saved ? t('Have you written the passphrase down outside of this server? Without it nobody can open the backups. Older backups keep the passphrase they were made with.') : '', t('Save'), put, t('Saved'))
}

// Actions that need the password
const prompt = reactive({ open: false, title: '', text: '', action: '', done: '', password: '', f: async (_: string) => {} })
const { busy: asking, error: wrong, run: runPrompt } = useAction()
function confirm(title: string, text: string, action: string, f: (password: string) => Promise<void>, done = '') {
  wrong.value = ''
  Object.assign(prompt, { open: true, title, text, action, f, done, password: '' })
}
const go = async () => (await runPrompt(() => prompt.f(prompt.password), prompt.done || undefined)) && (prompt.open = false)
const { busy: starting, error: startError, run: runStart } = useAction()
const start = async () => (await runStart(() => api('POST', '/backups'), t('The backup starts in a moment.'))) && refresh()
const fetchFile = (b: Backup) =>
  confirm(t('Download this backup?'), t('The file is encrypted. It opens only with the passphrase that was set when it was made.'), t('Download'), async (password) => {
    const { ticket } = await api<{ ticket: string }>('POST', `/backups/${b.id}/download`, { password })
    location.assign(`/api/v1/backups/download/${ticket}`)
  })
const remove = (b: Backup) =>
  confirm(
    t('Delete the backup of {0}?', when(b.created_at)),
    b.remote === 'stored' ? t('It is deleted from this server and from the storage. This cannot be undone.') : t('This cannot be undone.'),
    t('Delete'),
    async (password) => {
      await api('DELETE', `/backups/${b.id}`, { password })
      await refresh()
    },
    t('Backup deleted'),
  )
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Backups')" :text="t('Settings, accounts, statistics, uploaded files and certificates in one encrypted file.')">
      <button class="primary" :disabled="!list?.ready || !!busyNow || starting" @click="start"><Icon name="add" />{{ t('Back up now') }}</button>
    </PageHead>
    <p v-if="error || loadError || startError" class="note bad" role="alert">{{ error || loadError || startError }}</p>
    <template v-if="list">
      <p v-if="!list.service_online" class="note bad">{{ t('The backup service does not answer. Start it on the server with: docker compose up -d backup') }}</p>
      <p v-if="!list.ready" class="note warn">{{ t('No backups are made yet. Choose a passphrase and a time below.') }}</p>
      <p v-else-if="s && !s.enabled && !good.length" class="note warn">{{ t('Automatic backups are switched off.') }}</p>
      <p v-if="failed" class="note bad">{{ t('The last backup failed. The reason is in the list.') }}</p>

      <dl class="figures">
        <div>
          <dt><Icon name="ok" />{{ t('Last backup') }}</dt>
          <dd>{{ good[0] ? when(good[0].created_at) : '–' }}</dd>
        </div>
        <div>
          <dt><Icon name="clock" />{{ t('Next backup') }}</dt>
          <dd>{{ list.next_at ? when(list.next_at) : t('Off') }}</dd>
        </div>
        <div>
          <dt><Icon name="archive" />{{ t('On this server') }}</dt>
          <dd>{{ bytes(total) }}<small v-if="list.free_bytes >= 0">{{ t('{0} free', bytes(list.free_bytes)) }}</small></dd>
        </div>
      </dl>

      <section class="card scroll">
        <p v-if="!list.backups.length" class="empty">{{ t('There are no backups yet.') }}</p>
        <table v-else class="fold">
          <thead>
            <tr><th>{{ t('Time') }}</th><th>{{ t('State') }}</th><th>{{ t('Kept') }}</th><th class="n">{{ t('Size') }}</th><th></th></tr>
          </thead>
          <tbody>
            <tr v-for="b in list.backups" :key="b.id">
              <td>
                {{ when(b.created_at) }}<br /><small>{{ b.scheduled ? t('by schedule') : t('by hand') }}<template v-if="b.finished_at"> · {{ duration((Date.parse(b.finished_at) - Date.parse(b.created_at)) / 1000) }}</template></small>
              </td>
              <td :data-l="t('State')">
                <span v-if="b.remove" class="badge">{{ t('Is being deleted') }}</span>
                <span v-else-if="b.state === 'ready'" class="badge good">{{ t('Complete') }}</span>
                <template v-else-if="b.state === 'failed'">
                  <span class="badge bad">{{ t('Failed') }}</span><small class="why">{{ explain(b.error) }}</small>
                </template>
                <span v-else class="badge warn" role="status">{{ states[b.step] ?? states.waiting }}</span>
              </td>
              <td :data-l="t('Kept')">
                {{ [b.stored && t('On this server'), b.remote === 'stored' && t('In the storage')].filter(Boolean).join(', ') || '–' }}
                <small v-if="b.remote_error" class="why bad">{{ t('Storage: {0}', explain(b.remote_error)) }}</small>
              </td>
              <td class="n" :data-l="t('Size')">{{ b.size ? bytes(b.size) : '–' }}</td>
              <td class="actions">
                <button v-if="b.state === 'ready' && b.stored" class="plain" :disabled="b.remove" @click="fetchFile(b)">{{ t('Download') }}</button>
                <button v-if="b.state !== 'running'" class="plain danger" :disabled="b.remove" @click="remove(b)">{{ t('Delete') }}</button>
              </td>
            </tr>
          </tbody>
        </table>
      </section>
    </template>

    <form v-if="s" class="card stack" @submit.prevent="save">
      <div class="part">
        <div class="about">
          <h2>{{ t('Schedule') }}</h2>
          <p>{{ t('The streams go on during a backup. If the server was off at that time, the backup is made as soon as it runs again.') }}</p>
        </div>
        <div class="stack fields">
          <label class="check switch"><input v-model="s.enabled" type="checkbox" />{{ t('Make backups automatically') }}</label>
          <div class="cols narrow">
            <label class="field"
              >{{ t('How often') }}
              <select v-model="s.weekly">
                <option :value="false">{{ t('Every day') }}</option>
                <option :value="true">{{ t('Every week') }}</option>
              </select>
            </label>
            <label v-if="s.weekly" class="field"
              >{{ t('Day') }}
              <select v-model="s.weekday">
                <option v-for="d in weekdays" :key="d.n" :value="d.n">{{ d.name }}</option>
              </select>
            </label>
            <label class="field">{{ t('Time') }}<input v-model="s.time" type="time" required /></label>
            <label class="field">{{ t('Backups to keep') }}<input v-model.number="s.keep" type="number" min="1" max="365" required /></label>
          </div>
        </div>
      </div>
      <hr />
      <div class="part">
        <div class="about">
          <h2>{{ t('Passphrase') }}</h2>
          <p>{{ t('Encrypts every backup. Write it down and keep it outside of this server: without it nobody can open a backup.') }}</p>
        </div>
        <div class="stack fields">
          <label class="field">{{ t('Passphrase') }}<input v-model="s.passphrase" :type="show ? 'text' : 'password'" autocomplete="new-password" minlength="12" spellcheck="false" :required="s.enabled || s.remote.enabled" /><small>{{ t('At least 12 characters.') }}</small></label>
          <div class="row">
            <button type="button" @click="invent">{{ t('Make one up') }}</button>
            <label class="check"><input v-model="show" type="checkbox" />{{ t('Show') }}</label>
          </div>
        </div>
      </div>
      <hr />
      <div class="part">
        <div class="about">
          <h2>{{ t('Copy in another place') }}</h2>
          <p>{{ t('A backup on the same disk does not help when the disk fails. Any storage with the S3 protocol works, for example MinIO, Backblaze B2, Wasabi, Cloudflare R2 or Amazon S3.') }}</p>
        </div>
        <div class="stack fields">
          <label class="check switch"><input v-model="s.remote.enabled" type="checkbox" />{{ t('Send every backup to a storage') }}</label>
          <template v-if="s.remote.enabled">
            <label class="field">{{ t('Address') }}<input v-model="s.remote.endpoint" type="url" required placeholder="https://s3.example.com" spellcheck="false" /></label>
            <div class="cols narrow">
              <label class="field">{{ t('Bucket') }}<input v-model="s.remote.bucket" required spellcheck="false" autocapitalize="none" /></label>
              <label class="field">{{ t('Region') }}<input v-model="s.remote.region" required spellcheck="false" /></label>
              <label class="field">{{ t('Folder (optional)') }}<input v-model="s.remote.folder" spellcheck="false" /></label>
              <label class="field">{{ t('Backups to keep there') }}<input v-model.number="s.remote.keep" type="number" min="1" max="1000" required /></label>
            </div>
            <label class="field">{{ t('Access key') }}<input v-model="s.remote.access_key" required autocomplete="off" spellcheck="false" /></label>
            <label class="field">{{ t('Secret key') }}<input v-model="s.remote.secret_key" type="password" required autocomplete="new-password" /></label>
          </template>
        </div>
      </div>
      <div><button class="primary">{{ t('Save') }}</button></div>
    </form>

    <section class="card">
      <h2>{{ t('Restore') }}</h2>
      <p>{{ t('Unpack the same version of this software on a server without an installation, copy the backup file there and run this command. It asks for the passphrase.') }}</p>
      <div class="cmd"><Copy :text="`./restore.sh ${good[0]?.name ?? 'rootstation-20270101-040000'}.tar.gz.age`" /></div>
      <p class="muted">{{ t('Not in a backup: the IP addresses of the access log, which must not outlive their retention time, and the key of the 5651 archive. Keep the file secrets/archive_key in another safe place.') }}</p>
    </section>

    <Modal v-if="prompt.open" :title="prompt.title" @close="prompt.open = false">
      <form class="stack" @submit.prevent="go">
        <p v-if="prompt.text">{{ prompt.text }}</p>
        <label class="field">{{ t('Your password') }}<input v-model="prompt.password" type="password" required autocomplete="current-password" /></label>
        <p v-if="wrong" class="note bad" role="alert">{{ wrong }}</p>
        <div class="row">
          <button class="primary" :disabled="asking">{{ prompt.action }}</button>
          <button type="button" @click="prompt.open = false">{{ t('Cancel') }}</button>
        </div>
      </form>
    </Modal>
  </div>
</template>

<style scoped>
.figures dd {
  font-size: 1.28rem;
}
.why {
  display: block;
  margin-top: 4px;
  overflow-wrap: anywhere;
}
.why.bad {
  color: var(--bad);
}
.part {
  display: grid;
  gap: 16px 40px;
  grid-template-columns: minmax(0, 18rem) minmax(0, 34rem);
}
.about h2 {
  margin-bottom: 4px;
}
.about p {
  margin: 0;
  color: var(--muted);
}
.narrow {
  gap: 16px;
  grid-template-columns: repeat(auto-fit, minmax(9.5rem, 1fr));
  align-items: end;
}
.cmd {
  max-width: 40rem;
  margin-bottom: 12px;
}
@media (max-width: 60rem) {
  .part {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
