<script setup lang="ts">
defineProps<{ title: string; text?: string }>()
</script>

<template>
  <header class="head">
    <div class="bar">
      <slot name="picture" />
      <div class="what">
        <h1>{{ title }}</h1>
        <p v-if="text">{{ text }}</p>
      </div>
      <div class="row"><slot /></div>
    </div>
  </header>
</template>

<style scoped>
.head {
  margin: calc(-1 * var(--page-y)) calc(-1 * var(--page-x)) 0;
  padding: 0 var(--page-x);
  background: var(--surface);
  border-bottom: 1px solid var(--line);
}
.bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
  min-height: 64px;
  max-width: 100rem;
  padding: 12px 0;
}
.what {
  flex: 1 1 14rem;
  min-width: 0;
}
p {
  margin: 0;
  max-width: none;
  color: var(--muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
