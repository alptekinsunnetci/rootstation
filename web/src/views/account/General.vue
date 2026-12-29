<script setup lang="ts">
import { isAdmin } from '../../api'
import { lang, languages, setLang, t } from '../../i18n'
import { setTheme, theme, themes, type Theme } from '../../theme'

const value = (e: Event) => (e.target as HTMLSelectElement).value
</script>

<template>
  <section class="card split">
    <div class="about">
      <h2>{{ t('Language and appearance') }}</h2>
      <p>{{ t('Applies to this browser only.') }}</p>
    </div>
    <div class="stack fields">
      <label class="field"
        >{{ t('Language') }}
        <select :value="lang" @change="setLang(value($event))">
          <option v-for="(n, l) in languages" :key="l" :value="l">{{ n }}</option>
        </select></label
      >
      <label class="field"
        >{{ t('Appearance') }}
        <select :value="theme" @change="setTheme(value($event) as Theme)">
          <option v-for="[v, text] in themes" :key="v" :value="v">{{ text }}</option>
        </select></label
      >
    </div>
  </section>

  <section class="card split">
    <div class="about">
      <h2>{{ t('Name and e-mail address') }}</h2>
    </div>
    <p v-if="isAdmin()" class="last">{{ t('You change them in the list of users.') }} <RouterLink to="/users">{{ t('Users') }}</RouterLink></p>
    <p v-else class="last">{{ t('Your administrator can change them.') }}</p>
  </section>
</template>

<style scoped>
.last {
  margin: 0;
}
</style>
