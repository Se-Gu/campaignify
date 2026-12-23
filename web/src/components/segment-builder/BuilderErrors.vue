<script setup lang="ts">
// A list of field errors at one place in the builder. `source` says whether
// the builder's own mirror or the server (a 422) found it.
import { TESTIDS } from '../../testids.ts'
import type { BuilderError } from './draft.ts'

defineProps<{ errors: BuilderError[]; id?: string }>()
</script>

<template>
  <ul v-if="errors.length > 0" :id="id" class="errors">
    <li
      v-for="e in errors"
      :key="`${e.path}|${e.code}`"
      :data-testid="TESTIDS.builderError"
      :data-path="e.path"
      :data-code="e.code"
      :data-source="e.source"
    >
      {{ e.message }}
    </li>
  </ul>
</template>

<style scoped>
.errors {
  margin: 0;
  padding: var(--space-2) var(--space-3) var(--space-2) var(--space-5);
  border-radius: 8px;
  background: var(--danger-soft);
  color: var(--danger);
  font-size: 0.85rem;
  display: grid;
  gap: var(--space-1);
}
</style>
