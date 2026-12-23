<script setup lang="ts">
// Placeholder written by the main session at the start of Wave 4 so the
// flow can embed the builder through its contract. W4-web-builder replaces
// it with the real builder; only contract.ts is frozen.
import type { SegmentBuilderEmits, SegmentBuilderProps } from './contract.ts'
import { TESTIDS } from '../../testids.ts'

const props = defineProps<SegmentBuilderProps>()
const emit = defineEmits<SegmentBuilderEmits>()
</script>

<template>
  <div :data-testid="TESTIDS.builder">
    <button
      type="button"
      :data-testid="TESTIDS.builderSave"
      :disabled="props.saving || props.disabled"
      @click="emit('save', props.rule)"
    >
      Save
    </button>
    <button type="button" @click="emit('cancel')">Cancel</button>
  </div>
</template>
