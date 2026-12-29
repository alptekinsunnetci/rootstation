<script setup lang="ts">
import { computed, ref } from 'vue'
import { api, download, errorText } from '../../api'
import Copy from '../../components/Copy.vue'
import Icon from '../../components/Icon.vue'
import { t } from '../../i18n'
import type { Station } from '../../types'
import { ask, toast, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const picked = ref('')
const mount = computed(() => props.s.mounts.find((m) => m.name === picked.value) ?? props.s.mounts[0])
const c = computed(() => props.s.connection!)
const host = computed(() => c.value.host || location.hostname)
const base = computed(() => c.value.public_url || `http://${host.value}:${c.value.port}`)
const path = computed(() => `/${props.s.id}/${mount.value?.name}`)
const alias = computed(() => '/' + (mount.value?.alias || mount.value?.auto_alias))
const player = computed(() => `${base.value}/${props.s.id}/player`)
const embed = computed(() => `<iframe src="${player.value}" width="360" height="100" style="border:0" allow="autoplay" title="${props.s.name.replace(/[&"<>]/g, (x) => `&#${x.charCodeAt(0)};`)}"></iframe>`)

const password = ref('')
const { busy, error, run } = useAction()
async function reset() {
  if (!(await ask(t('Make a new password?'), t('The old password stops working at once. A running stream continues until the encoder reconnects.'), t('Make new password')))) return
  await run(async () => (password.value = (await api<{ source_password: string }>('POST', `/stations/${props.s.id}/password`)).source_password))
}
const profile = () => download('GET', `/stations/${props.s.id}/profile?mount=${mount.value?.name}`).catch((e) => toast(errorText(e), true))
</script>

<template>
  <div v-if="mount" class="stack">
    <label v-if="s.mounts.length > 1" class="field pick"
      >{{ t('Mount') }}
      <select v-model="picked">
        <option v-for="m in s.mounts" :key="m.name" :value="m.name === s.mounts[0]!.name ? '' : m.name">/{{ s.id }}/{{ m.name }}</option>
      </select>
    </label>
    <div class="cols">
      <section class="card">
        <h2>{{ t('For the encoder') }}</h2>
        <table>
          <tbody>
            <tr><th>{{ t('Server type') }}</th><td class="t">Icecast 2</td></tr>
            <tr><th>{{ t('Address') }}</th><td><Copy :text="host" /></td></tr>
            <tr>
              <th>{{ t('Port') }}</th>
              <td>
                <Copy :text="String(c.port)" /><small v-if="c.tls">{{ t('with TLS/SSL. Encoders without TLS use port {0}, if your administrator has opened it.', c.plain_port) }}</small>
              </td>
            </tr>
            <tr><th>{{ t('Mount') }}</th><td><Copy :text="path" /></td></tr>
            <tr><th>{{ t('Short mount') }}</th><td><Copy :text="alias" /><small>{{ t('For encoders that do not accept a second slash.') }}</small></td></tr>
            <tr><th>{{ t('User name') }}</th><td><Copy text="source" /></td></tr>
            <tr>
              <th>{{ t('Password') }}</th>
              <td>
                <template v-if="password"><Copy :text="password" /><small>{{ t('Shown only now.') }}</small></template>
                <button v-else :disabled="busy" @click="reset">{{ t('Make new password') }}</button>
                <p v-if="error" class="note bad" role="alert">{{ error }}</p>
              </td>
            </tr>
            <tr><th>{{ t('Format') }}</th><td class="t">MP3, AAC, Ogg Vorbis, Opus, FLAC<small v-if="s.quotas.max_bitrate_kbps">{{ t('up to {0} kbps', s.quotas.max_bitrate_kbps) }}<template v-if="s.quotas.max_bitrate_kbps < 1000">. {{ t('FLAC usually needs 700 to 1,000 kbps; your administrator can raise the limit.') }}</template></small></td></tr>
          </tbody>
        </table>
        <button @click="profile"><Icon name="download" />{{ t('Download connection profile') }}</button>
      </section>

      <div class="stack">
        <section class="card">
          <h2>{{ t('For listeners') }}</h2>
          <table>
            <tbody>
              <tr><th>{{ t('Stream') }}</th><td><Copy :text="base + path" /></td></tr>
              <tr v-if="s.hls_enabled"><th>HLS</th><td><Copy :text="base + path + '/hls.m3u8'" /><small>{{ t('Survives a change between Wi-Fi and mobile data.') }}</small></td></tr>
              <tr><th>{{ t('Song data') }}</th><td><Copy :text="`${base}/${s.id}/nowplaying.json`" /></td></tr>
            </tbody>
          </table>
        </section>
        <section class="card">
          <h2>{{ t('Player') }}</h2>
          <iframe :src="player" :title="t('Player')" width="360" height="100" allow="autoplay"></iframe>
          <p class="muted">{{ t('Paste this into your web site:') }}</p>
          <Copy :text="embed" />
        </section>
      </div>
    </div>
  </div>
</template>

<style scoped>
.pick {
  max-width: 22rem;
}
th {
  padding-block: 17px;
}
td {
  width: 100%;
}
.t {
  padding-block: 15px;
}
td small {
  display: block;
  margin-top: 4px;
}
iframe {
  border: 0;
  max-width: 100%;
  display: block;
  border-radius: 6px;
  margin-bottom: 12px;
}
</style>
