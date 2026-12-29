<script setup lang="ts">
import { computed, ref } from 'vue'
import { api } from '../../api'
import Copy from '../../components/Copy.vue'
import { num, since, when } from '../../format'
import { t } from '../../i18n'
import { instantProblem, qualityProblem, videoProblem } from '../../names'
import type { Station } from '../../types'
import BackupVideo from './BackupVideo.vue'
import Srt from './Srt.vue'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const c = computed(() => props.s.connection!)
const host = computed(() => c.value.host || location.hostname)
const base = computed(() => c.value.public_url || `http://${host.value}:${c.value.port}`)
const plain = computed(() => `rtmp://${host.value}:${c.value.rtmp_port}/live`)
const server = computed(() => (c.value.tls ? `rtmps://${host.value}:${c.value.port}/live` : plain.value))
const player = computed(() => `${base.value}/${props.s.id}/player`)
const embed = computed(
  () => `<iframe src="${player.value}" style="border:0;width:100%;aspect-ratio:16/9" allow="autoplay; fullscreen; picture-in-picture" title="${props.s.name.replace(/[&"<>]/g, (x) => `&#${x.charCodeAt(0)};`)}"></iframe>`,
)
const limit = computed(() => props.s.quotas.max_bitrate_kbps)

const key = ref('')
const { busy, error, run } = useAction()
async function reset() {
  if (!(await ask(t('Make a new stream key?'), t('The old key stops working at once, and a stream that is sent with it ends.'), t('Make new key')))) return
  await run(async () => (key.value = (await api<{ stream_key: string }>('POST', `/stations/${props.s.id}/password`)).stream_key))
}

const live = computed(() => props.s.live)
const { busy: kicking, error: kickError, run: runKick } = useAction()
async function kick() {
  if (!(await ask(t('Disconnect the encoder?'), t('The picture stops for all viewers. Most encoders connect again by themselves.'), t('Disconnect')))) return
  if (await runKick(() => api('DELETE', `/stations/${props.s.id}/mounts/video/source`), t('Encoder disconnected'))) emit('changed')
}
const share = (n: number) => num((100 * n) / Math.max(live.value?.line?.packets ?? 0, 1), 1)
const connection = computed(() => (live.value?.protocol ?? '').toUpperCase() + ' · ' + (live.value?.encrypted ? t('encrypted') : t('not encrypted')))
</script>

<template>
  <div class="cols">
    <div class="stack">
      <section class="card">
        <h2>{{ t('For the encoder') }}</h2>
        <table>
          <tbody>
            <tr><th>{{ t('Service') }}</th><td class="t">{{ t('Custom…') }}</td></tr>
            <tr>
              <th>{{ t('Server') }}</th>
              <td><Copy :text="server" /><small v-if="c.tls">{{ t('Encrypted. Encoders that cannot do this use {0}, if your administrator has opened the port.', plain) }}</small></td>
            </tr>
            <tr>
              <th>{{ t('Stream key') }}</th>
              <td>
                <template v-if="key"><Copy :text="key" /><small>{{ t('Shown only now.') }}</small></template>
                <button v-else :disabled="busy" @click="reset">{{ t('Make new key') }}</button>
                <p v-if="error" class="note bad" role="alert">{{ error }}</p>
              </td>
            </tr>
          </tbody>
        </table>
        <p class="muted">{{ t('These names are those of OBS Studio, under Settings › Stream. Other encoders have the same three fields.') }}</p>
      </section>
      <section class="card">
        <h2>{{ t('Settings of the encoder') }}</h2>
        <table>
          <tbody>
            <tr><th>{{ t('Video') }}</th><td class="t">H.264</td></tr>
            <tr><th>{{ t('Sound') }}</th><td class="t">AAC</td></tr>
            <tr><th>{{ t('Rate control') }}</th><td class="t">CBR<small v-if="limit">{{ t('up to {0} kbps, picture and sound together', num(limit)) }}</small></td></tr>
            <tr><th>{{ t('Keyframe interval') }}</th><td class="t">{{ t('2 seconds') }}<small>{{ t('It decides how far viewers are behind. With “automatic” it is often 8 to 10 seconds.') }}</small></td></tr>
            <tr v-if="s.video?.realtime"><th>{{ t('B-frames') }}</th><td class="t">0<small>{{ t('With x264 in OBS: tune “zerolatency”. WebRTC cannot show them.') }}</small></td></tr>
          </tbody>
        </table>
      </section>
      <Srt :s="s" :host="host" @changed="emit('changed')" />
      <BackupVideo :s="s" @changed="emit('changed')" />
    </div>

    <div class="stack">
      <section class="card">
        <h2>{{ t('Incoming stream') }}</h2>
        <template v-if="live?.source_connected">
          <dl class="facts">
            <div><dt>{{ t('Picture') }}</dt><dd>{{ live.width ? `${live.width} × ${live.height}` : '–' }}<small v-if="live.fps">{{ t('{0} pictures per second', num(live.fps, 2)) }}</small></dd></div>
            <div><dt>{{ t('Bit rate') }}</dt><dd>{{ live.video_kbps ? num(live.video_kbps) + ' kbps' : '–' }}</dd></div>
            <div><dt>{{ t('Keyframe interval') }}</dt><dd>{{ live.keyframe_seconds ? t('{0} seconds', num(live.keyframe_seconds, 1)) : '–' }}</dd></div>
            <div><dt>{{ t('Connected for') }}</dt><dd>{{ since(live.source_since!) }}</dd></div>
            <div><dt>{{ t('Connection') }}</dt><dd>{{ connection }}</dd></div>
            <div v-if="live.line"><dt>{{ t('Line') }}</dt><dd>{{ t('{0} ms round trip', num(live.line.rtt_ms, 0)) }}<small>{{ t('{0}% lost, {1}% sent again', share(live.line.lost), share(live.line.repeated)) }}</small></dd></div>
            <div><dt>{{ t('Encoder') }}</dt><dd>{{ live.encoder || '–' }}</dd></div>
            <div v-if="s.video?.qualities?.length"><dt>{{ t('Smaller qualities') }}</dt><dd>{{ live.qualities?.map((h) => h + 'p').join(', ') || '–' }}</dd></div>
            <div v-if="live.webrtc"><dt>{{ t('Viewers by WebRTC') }}</dt><dd>{{ num(live.webrtc.viewers) }}</dd></div>
          </dl>
          <p v-if="(live.keyframe_seconds ?? 0) > 4" class="note warn">{{ t('The keyframe interval is long, so viewers are far behind and wait long for the first picture. Set it to 2 seconds in the encoder.') }}</p>
          <p v-if="live.width && !live.sound" class="note warn">{{ t('The stream has no sound.') }}</p>
          <p v-if="live.quality_problem" class="note warn">{{ qualityProblem(live.quality_problem) }}</p>
          <p v-if="live.webrtc?.problem" class="note warn">{{ instantProblem(live.webrtc.problem) }}</p>
          <button :disabled="kicking" @click="kick">{{ t('Disconnect encoder') }}</button>
          <p v-if="kickError" class="note bad" role="alert">{{ kickError }}</p>
        </template>
        <p v-else class="empty">{{ live?.state === 'backup_file' ? t('No encoder is connected. Viewers see the backup video.') : t('No encoder is connected.') }}</p>
        <p v-if="live?.problem" class="note warn problem">{{ t('Last problem, {0}:', when(live.problem.at)) }} {{ videoProblem(live.problem.code, limit) }}</p>
      </section>
      <section class="card">
        <h2>{{ t('For viewers') }}</h2>
        <iframe :src="player + '?autoplay=0'" :title="t('Player')" allow="autoplay; fullscreen; picture-in-picture"></iframe>
        <p class="muted">{{ t('Paste this into your web site:') }}</p>
        <Copy :text="embed" />
        <p class="muted apps">{{ t('Address for apps and players such as VLC:') }}</p>
        <Copy :text="`${base}/${s.id}/live.m3u8`" />
        <template v-if="s.video?.realtime">
          <p class="muted apps">{{ t('Address for programs that receive WebRTC by WHEP:') }}</p>
          <Copy :text="`${base}/${s.id}/whep`" />
        </template>
      </section>
    </div>
  </div>
</template>

<style scoped>
th {
  padding-block: 17px;
}
td {
  width: 100%;
}
.t {
  padding-block: 15px;
}
td small,
dd small {
  display: block;
  margin-top: 4px;
}
.facts {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(10rem, 1fr));
  gap: 14px 24px;
  margin: 0 0 16px;
}
dt {
  color: var(--muted);
  font-size: 0.86rem;
}
dd {
  margin: 0;
  overflow-wrap: anywhere;
}
iframe {
  border: 0;
  width: 100%;
  aspect-ratio: 16 / 9;
  display: block;
  border-radius: 6px;
  background: #000;
  margin-bottom: 12px;
}
.apps,
.problem {
  margin-top: 12px;
}
</style>
