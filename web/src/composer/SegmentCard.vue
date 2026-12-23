<script setup lang="ts">
// The generated audience: its name, the rule as our server wrote it (never the
// model's prose), and who it reaches per channel after consent.
import { computed } from 'vue'
import type { ErrorBody, SegmentResponse } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'

const props = defineProps<{
  segment: SegmentResponse | null
  loading: boolean
  error: ErrorBody | null
  /** regenerate is not allowed after approval */
  editable: boolean
}>()
defineEmits<{ regenerate: [] }>()

const fmt = new Intl.NumberFormat('en')

const channels = computed(() => {
  const c = props.segment?.counts
  if (!c) return []
  return [
    { key: 'sms', label: 'SMS', testid: TESTIDS.segmentCountSms, counts: c.sms },
    { key: 'email', label: 'Email', testid: TESTIDS.segmentCountEmail, counts: c.email },
  ] as const
})
</script>

<template>
  <section class="card" :data-testid="TESTIDS.segmentCard" aria-labelledby="segment-heading">
    <div class="card-head">
      <h2 id="segment-heading">Audience</h2>
      <button
        v-if="editable"
        type="button"
        class="btn"
        :data-testid="TESTIDS.segmentRegenerate"
        :disabled="loading"
        @click="$emit('regenerate')"
      >
        {{ segment ? 'Regenerate' : 'Generate audience' }}
      </button>
    </div>

    <p v-if="loading" class="status" role="status">Finding the audience for this brief…</p>

    <ErrorNotice
      v-else-if="error"
      :data-testid="TESTIDS.segmentError"
      :error="error"
      title="Could not build the audience"
      retry-label="Try again"
      @retry="$emit('regenerate')"
    />

    <template v-else-if="segment">
      <div>
        <h3 :data-testid="TESTIDS.segmentName">{{ segment.rule.segment_name }}</h3>
        <p class="rule" :data-testid="TESTIDS.segmentRuleText">{{ segment.rule_text }}</p>
      </div>

      <dl class="counts">
        <div class="count">
          <dt>Matched</dt>
          <dd class="tabular" :data-testid="TESTIDS.segmentCountMatched">
            {{ fmt.format(segment.counts.matched) }}
          </dd>
          <dd class="muted small">people fit the rule</dd>
        </div>
        <div v-for="ch in channels" :key="ch.key" class="count">
          <dt>{{ ch.label }} reachable</dt>
          <dd class="tabular" :data-testid="ch.testid">{{ fmt.format(ch.counts.reachable) }}</dd>
          <dd class="muted small">
            {{ fmt.format(ch.counts.no_consent) }} no consent ·
            {{ fmt.format(ch.counts.invalid_address) }} invalid ·
            {{ fmt.format(ch.counts.duplicate_address) }} duplicate
          </dd>
        </div>
      </dl>

      <div v-if="segment.rule.assumptions.length > 0" :data-testid="TESTIDS.segmentAssumptions">
        <h3>Assumptions</h3>
        <ul class="list">
          <li v-for="(a, i) in segment.rule.assumptions" :key="i">{{ a }}</li>
        </ul>
      </div>
      <div
        v-if="segment.rule.unsupported.length > 0"
        class="notice notice-warn"
        :data-testid="TESTIDS.segmentUnsupported"
      >
        <h3>Parts of the brief the rule cannot express</h3>
        <ul class="list">
          <li v-for="(u, i) in segment.rule.unsupported" :key="i">{{ u }}</li>
        </ul>
      </div>
    </template>

    <p v-else class="muted">No audience yet. Generate one from the brief.</p>
  </section>
</template>

<style scoped>
.rule {
  margin: var(--space-2) 0 0;
}
.counts {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: var(--space-3);
}
.count {
  border: 1px solid var(--line);
  border-radius: 8px;
  padding: var(--space-3) var(--space-4);
}
.count dt {
  font-size: 0.85rem;
  color: var(--ink-soft);
}
.count dd {
  margin: 0;
}
.count dd.tabular {
  font-size: 1.5rem;
  font-weight: 700;
}
.small {
  font-size: 0.8rem;
}
.list {
  margin: var(--space-1) 0 0;
  padding-left: var(--space-5);
}
</style>
