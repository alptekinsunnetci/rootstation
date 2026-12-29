<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { onMounted, ref } from 'vue'
import { api, get } from '../api'
import { t } from '../i18n'
import { useAction } from '../ui'

interface All {
  general: { timezone: string }
  limits: { max_listeners: number; max_listeners_per_ip: number; public_status: boolean; hide_listeners: boolean; max_viewers: number; video_mbps: number }
  tls: { stream_domain: string; panel_domain: string; email: string }
  retention: { ip_days: number; session_days: number; audit_days: number; min_group: number }
  geo: { account_id: string; license_key: string }
  home: { html: string; directory: boolean }
}
const s = ref<All>()
const reason = ref('')
const { error, run } = useAction()
// The saved domain: an unsaved one has no page yet.
const address = ref('')
const note = () => (address.value = s.value!.tls.stream_domain && `https://${s.value!.tls.stream_domain}/`)
onMounted(() => run(async () => ((s.value = await get<All>('/settings')), note())))

const failed = ref('')
const { busy, error: saveError, run: runSave } = useAction()
async function save(section: keyof All) {
  failed.value = section
  const why = section === 'retention' ? reason.value : ''
  if (await runSave(() => api('PUT', `/settings/${section}`, { value: s.value![section], reason: why }), t('Saved'))) {
    if (why) reason.value = ''
    if (section === 'tls') note()
    // The server puts its built-in page in place of an empty one.
    if (section === 'home' && !s.value!.home.html.trim()) await run(async () => (s.value!.home = (await get<All>('/settings')).home))
  }
}
const zones = Intl.supportedValuesOf?.('timeZone') ?? ['Europe/Istanbul', 'UTC']
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Settings')" />
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <template v-if="s">
      <form class="card split" @submit.prevent="save('tls')">
        <div class="about">
          <h2>{{ t('Domains and HTTPS') }}</h2>
          <p>{{ t('Certificates come from Let’s Encrypt and are renewed automatically. The domains must point to this server and ports 80 and 443 must be open.') }}</p>
        </div>
        <div class="stack fields">
          <label class="field">{{ t('Stream domain') }}<input v-model="s.tls.stream_domain" placeholder="yayin.example.com" spellcheck="false" /></label>
          <label class="field">{{ t('Panel domain') }}<input v-model="s.tls.panel_domain" placeholder="panel.example.com" spellcheck="false" /></label>
          <label class="field">{{ t('E-mail address for Let’s Encrypt') }}<input v-model="s.tls.email" type="email" /></label>
          <p v-if="saveError && failed === 'tls'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>

      <form class="card split" @submit.prevent="save('retention')">
        <div class="about">
          <h2>{{ t('Retention') }}</h2>
          <p>{{ t('Shorter times take effect the same day: older data is deleted and cannot be restored.') }}</p>
        </div>
        <div class="stack fields">
          <label class="field">{{ t('Full IP addresses in the access log (days)') }}<input v-model.number="s.retention.ip_days" type="number" min="1" max="90" required /></label>
          <label class="field">{{ t('Listening sessions without IP address (days)') }}<input v-model.number="s.retention.session_days" type="number" min="1" max="730" required /><small>{{ t('Then only daily totals remain.') }}</small></label>
          <label class="field">{{ t('Smallest group shown in totals (sessions)') }}<input v-model.number="s.retention.min_group" type="number" min="2" max="1000" required /></label>
          <label class="field">{{ t('Activity log (days)') }}<input v-model.number="s.retention.audit_days" type="number" min="30" max="3650" required /></label>
          <label class="field">{{ t('Reason for the change') }}<input v-model="reason" required minlength="5" maxlength="500" /></label>
          <p v-if="saveError && failed === 'retention'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>

      <form class="card split" @submit.prevent="save('limits')">
        <div class="about">
          <h2>{{ t('Limits') }}</h2>
        </div>
        <div class="stack fields">
          <label class="field">{{ t('Most listeners on this server (0 = no limit)') }}<input v-model.number="s.limits.max_listeners" type="number" min="0" required /><small>{{ t('A 1 Gbps line carries about 7,800 listeners at 128 kbps.') }}</small></label>
          <label class="field">{{ t('Most connections per IP address (0 = no limit)') }}<input v-model.number="s.limits.max_listeners_per_ip" type="number" min="0" required /></label>
          <label class="field">{{ t('Most viewers of video on this server (0 = no limit)') }}<input v-model.number="s.limits.max_viewers" type="number" min="0" required /></label>
          <label class="field">{{ t('Highest traffic of video in Mbps (0 = no limit)') }}<input v-model.number="s.limits.video_mbps" type="number" min="0" required /><small>{{ t('Above it no new viewers are let in, so that the radio streams keep their share of the line. 500 Mbps are about 160 viewers at 3 Mbps. Every server has this limit for itself.') }}</small></label>
          <label class="check switch"><input v-model="s.limits.public_status" type="checkbox" />{{ t('Show the public status page (status-json.xsl)') }}</label>
          <label class="check switch"><input v-model="s.limits.hide_listeners" type="checkbox" />{{ t('Hide listener numbers from the public') }}</label>
          <p v-if="saveError && failed === 'limits'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>

      <form class="card split" @submit.prevent="save('geo')">
        <div class="about">
          <h2>{{ t('Country and city') }}</h2>
          <p>
            {{ t('Uses GeoLite databases by MaxMind. Create a free account there and enter your account ID and license key; the databases are then downloaded and kept up to date.') }}
            <a href="https://www.maxmind.com/en/geolite2/signup" target="_blank" rel="noreferrer">maxmind.com</a>
          </p>
        </div>
        <div class="stack fields">
          <label class="field">{{ t('Account ID') }}<input v-model="s.geo.account_id" autocomplete="off" inputmode="numeric" /></label>
          <label class="field">{{ t('License key') }}<input v-model="s.geo.license_key" type="password" autocomplete="new-password" /></label>
          <small>{{ t('This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.') }}</small>
          <p v-if="saveError && failed === 'geo'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>

      <form class="card split" @submit.prevent="save('general')">
        <div class="about">
          <h2>{{ t('Reports') }}</h2>
        </div>
        <div class="stack fields">
          <label class="field"
            >{{ t('Time zone') }}<input v-model="s.general.timezone" list="zones" required spellcheck="false" /><small>{{ t('Days in reports begin at midnight in this zone.') }}</small></label
          >
          <datalist id="zones"><option v-for="z in zones" :key="z" :value="z" /></datalist>
          <p v-if="saveError && failed === 'general'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>

      <form class="card split wide" @submit.prevent="save('home')">
        <div class="about">
          <h2>{{ t('Home page') }}</h2>
          <p>
            {{ t('Visitors see this page when they open the address of the streams without a station.') }}
            <a v-if="address" :href="address" target="_blank" rel="noreferrer">{{ address }}</a>
          </p>
        </div>
        <div class="stack fields">
          <label class="field"
            >{{ t('HTML code') }}<textarea v-model="s.home.html" rows="16" spellcheck="false" class="code" placeholder="<h1>Radyo</h1>"></textarea
            ><small>{{ t('At most 256 KB. Leave it empty for the built-in page. Scripts run in the browsers of all visitors, so only paste code you trust.') }}</small></label
          >
          <label class="check switch"
            ><input v-model="s.home.directory" type="checkbox" /><span
              >{{ t('List of all public stations') }}<br /><small>{{ t('Shows every station with a public page.') }} <a v-if="address" :href="address + 'stations'" target="_blank" rel="noreferrer">{{ address }}stations</a></small></span
            ></label
          >
          <p v-if="saveError && failed === 'home'" class="note bad" role="alert">{{ saveError }}</p>
          <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
        </div>
      </form>
    </template>
  </div>
</template>

<style scoped>
.code {
  font-family: ui-monospace, Consolas, monospace;
  font-size: 0.9rem;
  resize: vertical;
}
</style>
