<script setup lang="ts">
// An error with its field-level details and the actions that recover from it.
import type { ErrorBody } from '../api/types.ts'

defineProps<{
  error: ErrorBody
  title?: string
  retryLabel?: string
}>()
defineEmits<{ retry: [] }>()
</script>

<template>
  <div class="error" role="alert">
    <p class="error-title">{{ title ?? 'Something went wrong' }}</p>
    <p class="error-message">{{ error.message }}</p>
    <ul v-if="error.fields && error.fields.length > 0" class="error-fields">
      <li v-for="(f, i) in error.fields" :key="i">
        <code v-if="f.path">{{ f.path }}</code> {{ f.message }}
      </li>
    </ul>
    <div class="row">
      <button v-if="retryLabel" type="button" class="btn" @click="$emit('retry')">
        {{ retryLabel }}
      </button>
      <slot />
    </div>
  </div>
</template>

<style scoped>
.error {
  background: var(--danger-soft);
  color: var(--danger);
  border-radius: 8px;
  padding: var(--space-3) var(--space-4);
  display: grid;
  gap: var(--space-2);
}
.error p {
  margin: 0;
}
.error-title {
  font-weight: 600;
}
.error-message {
  color: var(--ink);
}
.error-fields {
  margin: 0;
  padding-left: var(--space-5);
  color: var(--ink);
}
.error-fields code {
  font-family: var(--mono);
  font-size: 0.85em;
}
</style>
