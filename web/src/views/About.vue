<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { get } from '../api'
import PageHead from '../components/PageHead.vue'
import { t } from '../i18n'
import { useAction } from '../ui'

const s = ref<{ version: string; source_code_url: string }>()
const { error, run } = useAction()
onMounted(() => run(async () => (s.value = await get('/setup'))))

const features = computed(() => [
  t('Each station is either radio or video. A fault in the video part does not interrupt the radio streams.'),
  t('Radio: takes MP3, AAC, Ogg Vorbis, Opus and FLAC from any program that can connect to Icecast 2, and passes the sound on without encoding it again.'),
  t('Video: takes H.264 and AAC from OBS Studio and similar programs by RTMP, RTMPS or SRT, and plays by HLS or, almost without delay, by WebRTC.'),
  t('Video broadcasts can be recorded, offered in several qualities and sent on to platforms such as YouTube and Twitch.'),
  t('Listeners get an Icecast-compatible stream or HLS, and every station has a ready-made player and, if you like, a public page.'),
  t('When an encoder drops out, a backup stream or file takes over; the listeners stay connected.'),
  t('Certificates for HTTPS are obtained and renewed automatically.'),
  t('Encrypted backups by schedule, also to a storage in another place.'),
  t('Statistics by country, network, player and song, without IP addresses.'),
  t('Several servers can share the listeners. When one fails, they move to another.'),
])
const parts = computed(() => [
  ['Go, golang.org/x', t('Programming language and its libraries'), 'BSD 3-Clause'],
  ['Vue, Vue Router', t('This panel'), 'MIT'],
  ['Fluent UI (Microsoft)', t('Icons, greys and shadows of this panel'), 'MIT'],
  ['hls.js', t('HLS in the player'), 'Apache 2.0'],
  ['CertMagic, ACMEz', t('Certificates from Let’s Encrypt'), 'Apache 2.0'],
  ['Pion WebRTC', t('Video without delay'), 'MIT'],
  ['pgx', t('Connection to PostgreSQL'), 'MIT'],
  ['maxminddb-golang', t('Reads the country and city databases'), 'ISC'],
  ['Natural Earth', t('Outlines of the countries on the map'), t('Public domain')],
  ['age', t('Encryption of the backups'), 'BSD 3-Clause'],
  ['fpdf', t('PDF reports'), 'MIT'],
  ['DejaVu', t('Font of the PDF reports'), 'Bitstream Vera'],
  ['digitorus/timestamp', t('Timestamps of the 5651 records'), 'BSD 2-Clause'],
  ['rsc.io/qr', t('QR code for two-factor sign-in'), 'BSD 3-Clause'],
])
const programs = computed(() => [
  ['FFmpeg', t('Converts backup files, makes extra qualities of radio and video, and the sound for WebRTC'), 'GPL 3+'],
  ['PostgreSQL', t('Database for stations, users and settings'), 'PostgreSQL License'],
  ['ClickHouse', t('Database for the statistics'), 'Apache 2.0'],
])
</script>

<template>
  <div class="stack">
    <PageHead :title="t('About')" />
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>

    <section class="card intro">
      <img src="/logo.svg" alt="rootStation" width="136" height="59" />
      <div>
        <h2>rootStation Broadcast Server</h2>
        <p v-if="s?.version" class="muted">{{ t('Version {0}', s.version) }}</p>
        <p>{{ t('Streaming server for radio and live video. It runs many stations on one server and brings its own web panel.') }}</p>
        <ul>
          <li v-for="f in features" :key="f">{{ f }}</li>
        </ul>
      </div>
    </section>

    <div class="cols">
      <section class="card">
        <h2>rootStation Studio</h2>
        <p>{{ t('rootStation Studio is broadcast automation for FM and internet radio: it plans the music hour by hour, places the adverts and runs the live programme. It is a separate Windows program with its own licence.') }}</p>
        <p>{{ t('rootStation Studio is a product of {0}', 'Ciklet Tasarım ve İletişim Tic. Ltd. Şti.') }}</p>
        <div class="row">
          <a class="button" href="https://rootstation.com" target="_blank" rel="noopener">rootstation.com</a>
          <a class="button" href="mailto:destek@rootstation.com">destek@rootstation.com</a>
        </div>
      </section>

      <section class="card">
        <h2>{{ t('Licence') }}</h2>
        <p>{{ t('This server is under the rootStation Community License. You may use the unmodified software free of charge, also commercially, and pass it on.') }}</p>
        <p>{{ t('You may change it for purposes that are not commercial. Using, offering or selling a modified version commercially is not allowed without written permission.') }}</p>
        <p>{{ t('It comes without any warranty, as far as the law permits.') }}</p>
        <div class="row">
          <a class="button" href="/licenses/rootstation.txt" target="_blank">{{ t('Text of the licence') }}</a>
          <a v-if="s?.source_code_url" class="button" :href="s.source_code_url" target="_blank" rel="noopener">{{ t('Source code') }}</a>
        </div>
      </section>
    </div>

    <section class="card">
      <h2>{{ t('Software of others') }}</h2>
      <p class="muted">{{ t('The main components. The full list holds every component with its copyright notice and licence text.') }}</p>
      <div class="scroll">
        <table>
          <thead>
            <tr><th>{{ t('Name') }}</th><th>{{ t('Used for') }}</th><th>{{ t('Licence') }}</th></tr>
          </thead>
          <tbody>
            <tr v-for="[n, use, l] in parts" :key="n"><td>{{ n }}</td><td>{{ use }}</td><td>{{ l }}</td></tr>
          </tbody>
          <tbody>
            <tr><th colspan="3" scope="rowgroup">{{ t('Separate programs that run beside the server') }}</th></tr>
            <tr v-for="[n, use, l] in programs" :key="n"><td>{{ n }}</td><td>{{ use }}</td><td>{{ l }}</td></tr>
          </tbody>
        </table>
      </div>
      <a class="button all" href="/licenses/third-party.txt" target="_blank">{{ t('Full list with licence texts') }}</a>
      <p class="hint"><small>{{ t('This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.') }}<br />{{ t('Names and trademarks such as Icecast, SHOUTcast, Microsoft and Let’s Encrypt belong to their owners, who have no connection with this product.') }}</small></p>
    </section>
  </div>
</template>

<style scoped>
.intro {
  display: flex;
  flex-wrap: wrap;
  gap: 20px 32px;
  align-items: flex-start;
}
.intro > div {
  flex: 1 1 20rem;
}
.intro h2,
.intro h2 + p {
  margin-bottom: 4px;
}
ul {
  margin: 0;
  padding-left: 20px;
  max-width: 72ch;
}
li + li {
  margin-top: 4px;
}
.all {
  margin-top: 12px;
}
.hint {
  margin: 12px 0 0;
}
</style>
