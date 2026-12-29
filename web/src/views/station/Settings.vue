<script setup lang="ts">
import { reactive } from 'vue'
import { useRouter } from 'vue-router'
import { api, isAdmin } from '../../api'
import { t } from '../../i18n'
import { isVideo } from '../../station'
import type { Station } from '../../types'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const router = useRouter()
const base = `/stations/${props.s.id}`
const { name, description, genre, url, metadata_charset, hls_enabled, player_accent, player_background, player_mount } = props.s
const f = reactive({ name, description, genre, url, metadata_charset, hls_enabled, player_accent, player_background, player_mount, video: props.s.video && { low_latency: !!props.s.video.low_latency, realtime: !!props.s.video.realtime, backup_minutes: props.s.video.backup_minutes || 10 } })
const video = isVideo(props.s)
const extra = [48, 64, 96, 128, 192] // the media service knows these
const a = reactive({ disabled: props.s.disabled, renditions: [...props.s.renditions], quotas: { ...props.s.quotas }, record_gb: props.s.video?.record_gb, qualities: props.s.video && [...(props.s.video.qualities ?? [])] })
const heights = [1080, 720, 480, 360] // the transcoder knows these
const { busy, error, run } = useAction()
const { busy: aBusy, error: aError, run: aRun } = useAction()
const { busy: lBusy, error: lError, run: lRun } = useAction()

const save = async () => (await run(() => api('PUT', base, f), t('Saved'))) && emit('changed')
const saveAdmin = async () => (await aRun(() => api('PUT', base + '/admin', a), t('Saved'))) && emit('changed')
async function logo(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  if (file && (await lRun(() => api('PUT', base + '/logo', file), t('Logo saved')))) emit('changed')
  input.value = ''
}
const noLogo = async () => (await lRun(() => api('DELETE', base + '/logo'), t('Logo removed'))) && emit('changed')
async function remove() {
  if (!(await ask(t('Delete {0}?', props.s.name), t('All listeners are disconnected. Settings, backup file and passwords are deleted. Statistics stay until their retention time ends.'), t('Delete station')))) return
  if (await aRun(() => api('DELETE', base), t('Station deleted'))) router.push('/')
}
</script>

<template>
  <div class="cols">
    <form class="card stack" @submit.prevent="save">
      <h2>{{ t('Station') }}</h2>
      <label class="field">{{ t('Name') }}<input v-model="f.name" required maxlength="100" /></label>
      <label class="field">{{ t('Description') }}<textarea v-model="f.description" rows="2" maxlength="500"></textarea></label>
      <label class="field">{{ t('Genre') }}<input v-model="f.genre" maxlength="100" /></label>
      <label class="field">{{ t('Web site') }}<input v-model="f.url" type="url" placeholder="https://" maxlength="300" /></label>
      <label v-if="f.video" class="check switch"
        ><input v-model="f.video.low_latency" type="checkbox" /><span>{{ t('Low latency') }}<br /><small>{{ t('Viewers are about 2 to 4 seconds behind, without it 4 to 10. Turn it off if the encoder or the viewers have a poor line.') }}</small></span></label
      >
      <label v-if="f.video" class="check switch"
        ><input v-model="f.video.realtime" type="checkbox" /><span>{{ t('WebRTC') }}<br /><small>{{ t('Viewers see the picture almost at once, for programmes that talk with them. The encoder must not use B-frames, and your administrator has to open a UDP port. Where it does not work, the player takes HLS.') }}</small></span></label
      >
      <label v-if="f.video" class="field">{{ t('Longest time for the backup video, in minutes') }}<input v-model.number="f.video.backup_minutes" type="number" min="1" max="1440" required /></label>
      <label v-if="!video" class="field"
        >{{ t('Character set of song titles') }}
        <select v-model="f.metadata_charset">
          <option value="windows-1254">{{ t('Turkish (Windows-1254)') }}</option>
          <option value="windows-1252">{{ t('Western European (Windows-1252)') }}</option>
        </select>
        <small>{{ t('Only used when an encoder does not send UTF-8.') }}</small></label
      >
      <label v-if="!video" class="check switch"
        ><input v-model="f.hls_enabled" type="checkbox" /><span>{{ t('Offer HLS') }}<br /><small>{{ t('Listeners are 15 to 20 seconds behind, but keep listening when their network changes.') }}</small></span></label
      >
      <h3>{{ t('Player') }}</h3>
      <div class="row">
        <label class="field">{{ t('Accent') }}<input v-model="f.player_accent" type="color" /></label>
        <label class="field">{{ t('Background') }}<input v-model="f.player_background" type="color" /></label>
        <label v-if="s.mounts.length > 1" class="field"
          >{{ t('Plays') }}
          <select v-model="f.player_mount">
            <option value="">{{ t('First mount') }}</option>
            <option v-for="m in s.mounts" :key="m.name" :value="m.name">{{ m.name }}</option>
          </select></label
        >
      </div>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
    </form>

    <div class="stack">
      <section class="card">
        <h2>{{ t('Logo') }}</h2>
        <p class="muted">{{ s.has_logo ? t('The player shows your logo.') : t('Shown in the player. PNG, JPEG or WebP, square.') }}</p>
        <p v-if="lError" class="note bad" role="alert">{{ lError }}</p>
        <div class="row">
          <label class="button"><input type="file" accept="image/png,image/jpeg,image/webp" hidden :disabled="lBusy" @change="logo" />{{ s.has_logo ? t('Replace logo') : t('Upload logo') }}</label>
          <button v-if="s.has_logo" type="button" class="danger" :disabled="lBusy" @click="noLogo">{{ t('Remove') }}</button>
        </div>
      </section>
      <form v-if="isAdmin()" class="card stack" @submit.prevent="saveAdmin">
        <h2>{{ t('Limits (administrator)') }}</h2>
        <label class="field">{{ video ? t('Most viewers (0 = no limit)') : t('Most listeners (0 = no limit)') }}<input v-model.number="a.quotas.max_listeners" type="number" min="0" required /></label>
        <label class="field">{{ t('Traffic per month in GB (0 = no limit)') }}<input v-model.number="a.quotas.monthly_traffic_gb" type="number" min="0" required /></label>
        <label class="field">{{ video ? t('Highest bit rate in kbps (0 = 50,000)') : t('Highest bit rate in kbps (0 = no limit)') }}<input v-model.number="a.quotas.max_bitrate_kbps" type="number" min="0" required /></label>
        <label v-if="video" class="field">{{ t('Space for recordings in GB (0 = none)') }}<input v-model.number="a.record_gb" type="number" min="0" max="100000" required /></label>
        <label v-if="!video" class="field">{{ t('Number of mounts') }}<input v-model.number="a.quotas.max_mounts" type="number" min="1" required /></label>
        <fieldset v-if="a.qualities" class="field">
          <legend>{{ t('Smaller qualities') }}</legend>
          <div class="row">
            <label v-for="h in heights" :key="h" class="check"><input v-model="a.qualities" type="checkbox" :value="h" />{{ h }}p</label>
          </div>
          <small>{{ t('Players choose by connection speed. Only those below the picture of the encoder are made. This takes much processor time for as long as the station is on air.') }}</small>
        </fieldset>
        <fieldset v-if="!video" class="field">
          <legend>{{ t('Extra HLS qualities') }}</legend>
          <div class="row">
            <label v-for="k in extra" :key="k" class="check"
              ><input v-model="a.renditions" type="checkbox" :value="k" :disabled="!a.renditions.includes(k) && a.renditions.length >= 3" />{{ k }} kbps</label
            >
          </div>
          <small>{{ t('Players choose by connection speed. Each quality uses processor time on the server, for every mount that is on air. Only qualities below the incoming stream are made.') }}</small>
        </fieldset>
        <label class="check switch"><input v-model="a.disabled" type="checkbox" />{{ t('Station is switched off') }}</label>
        <p v-if="aError" class="note bad" role="alert">{{ aError }}</p>
        <div class="row between">
          <button class="primary" :disabled="aBusy">{{ t('Save') }}</button>
          <button type="button" class="danger" :disabled="aBusy" @click="remove">{{ t('Delete station') }}</button>
        </div>
      </form>
    </div>
  </div>
</template>
