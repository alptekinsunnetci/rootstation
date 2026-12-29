<script setup lang="ts">
import TwoFactor from '../../components/TwoFactor.vue'
import { t } from '../../i18n'
</script>

<template>
  <section class="card split">
    <div class="about">
      <h2>{{ t('Two-factor sign-in') }}</h2>
      <p>{{ t('Besides your password, signing in then needs a code from an app on your phone.') }}</p>
    </div>
    <TwoFactor />
  </section>
</template>
