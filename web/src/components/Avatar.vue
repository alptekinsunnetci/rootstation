<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{ name: string; round?: boolean; size?: number }>()
const initials = computed(() => {
  const words = props.name.split(/[\s._@-]+/).filter(Boolean)
  return ((words[0]?.[0] ?? '?') + (words[1]?.[0] ?? '')).toLocaleUpperCase()
})
// The same name always gets the same colour.
const colour = computed(() => [...props.name].reduce((n, c) => (n * 31 + c.codePointAt(0)!) % 8, 0))
</script>

<template>
  <span class="avatar" :class="['c' + colour, { round }]" :style="{ '--size': (size ?? 32) + 'px' }" aria-hidden="true">{{ initials }}</span>
</template>

<style scoped>
.avatar {
  width: var(--size);
  height: var(--size);
  flex: none;
  display: inline-grid;
  place-items: center;
  border-radius: calc(var(--size) / 7);
  font-size: calc(var(--size) * 0.38);
  font-weight: 600;
  line-height: 1;
  color: light-dark(var(--deep), var(--pale));
  background: light-dark(var(--pale), var(--deep));
}
.round {
  border-radius: 50%;
}
.c0 {
  --pale: #c8d1fa;
  --deep: #2c3c85;
}
.c1 {
  --pale: #9bd9db;
  --deep: #02494c;
}
.c2 {
  --pale: #efc4ad;
  --deep: #712d09;
}
.c3 {
  --pale: #d9a7e0;
  --deep: #4c0d55;
}
.c4 {
  --pale: #bdd99b;
  --deep: #294903;
}
.c5 {
  --pale: #eca5d1;
  --deep: #6b0043;
}
.c6 {
  --pale: #94c8d4;
  --deep: #00333f;
}
.c7 {
  --pale: #d2ccf8;
  --deep: #3f3682;
}
</style>
