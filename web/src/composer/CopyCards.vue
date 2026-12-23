<script setup lang="ts">
// The SMS and email copy, streamed in as the model writes it.
// Wave 1 shows it read-only; editing and the worst-case counters come later
// (implementation plan, Waves 3 and 4). The counters here count the template's
// code points only: placeholders are not yet rendered at their worst case, so
// the server's validator, not this number, decides whether the copy fits.
import { computed } from 'vue'
import type { Content, ErrorBody } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'
import type { ContentStreamState, ContentText } from './contentStream.ts'

const props = defineProps<{
  content: Content | null
  stream: ContentStreamState | null
  /** the stream is open */
  streaming: boolean
  /** the request failed outside the stream (HTTP error, dropped connection) */
  error: ErrorBody | null
  copyStale: boolean
  hasSegment: boolean
  editable: boolean
}>()
defineEmits<{ generate: []; cancel: [] }>()

const SMS_LIMIT = 160
const SUBJECT_LIMIT = 80

/** Length in Unicode code points, as the server counts (docs/api.md). */
const codePoints = (s: string) => [...s].length

/**
 * What the cards show: the live text while streaming; after content.error the
 * last attempt (the copy the human will fix); otherwise the saved copy. A
 * stream cut off or stopped saved nothing, so the saved copy shows again.
 */
const text = computed<ContentText | null>(() => {
  const s = props.stream
  if (s !== null && (props.streaming || s.error !== null)) return s.text
  return props.content
})

const streamError = computed(() => props.stream?.error ?? null)
const lastReset = computed(() => props.stream?.resets.at(-1) ?? null)
const failure = computed(() => streamError.value ?? props.error)
const hasText = computed(() => {
  const t = text.value
  return t !== null && (t.sms !== '' || t.email_subject !== '' || t.email_body !== '')
})
</script>

<template>
  <section class="card" aria-labelledby="copy-heading" :aria-busy="streaming">
    <div class="card-head">
      <h2 id="copy-heading">Message copy</h2>
      <div class="row">
        <p v-if="streaming" class="status" role="status" :data-testid="TESTIDS.copyStreaming">
          Writing<template v-if="stream && stream.attempt > 1"> (attempt {{ stream.attempt }})</template>…
        </p>
        <button v-if="streaming" type="button" class="btn" @click="$emit('cancel')">Stop</button>
        <button
          v-else-if="editable && hasSegment"
          type="button"
          class="btn"
          :data-testid="hasText ? TESTIDS.copyRegenerate : TESTIDS.copyGenerate"
          @click="$emit('generate')"
        >
          {{ hasText ? 'Regenerate copy' : 'Write copy' }}
        </button>
      </div>
    </div>

    <div v-if="copyStale && !streaming" class="notice notice-warn" :data-testid="TESTIDS.copyStaleBanner">
      The audience changed after this copy was written. Check it still fits, or regenerate it.
    </div>

    <p v-if="streaming && lastReset" class="notice notice-warn">
      The previous draft did not pass validation ({{ lastReset.errors.map((e) => e.message).join('; ') }}),
      so it is being rewritten.
    </p>

    <ErrorNotice
      v-if="failure && !streaming"
      :data-testid="TESTIDS.copyError"
      :error="failure"
      title="Could not write valid copy"
      :retry-label="editable && hasSegment ? 'Try again' : undefined"
      @retry="$emit('generate')"
    />

    <template v-if="text && (hasText || streaming)">
      <div class="field">
        <div class="field-head">
          <label for="copy-sms">SMS</label>
          <span class="muted tabular" :data-testid="TESTIDS.copySmsCounter">
            {{ codePoints(text.sms) }} / {{ SMS_LIMIT }} in the template
          </span>
        </div>
        <textarea id="copy-sms" :data-testid="TESTIDS.copySms" :value="text.sms" rows="3" readonly />
      </div>
      <div class="field">
        <div class="field-head">
          <label for="copy-subject">Email subject</label>
          <span class="muted tabular" :data-testid="TESTIDS.copySubjectCounter">
            {{ codePoints(text.email_subject) }} / {{ SUBJECT_LIMIT }} in the template
          </span>
        </div>
        <textarea
          id="copy-subject"
          :data-testid="TESTIDS.copySubject"
          :value="text.email_subject"
          rows="1"
          readonly
        />
      </div>
      <div class="field">
        <label for="copy-body">Email body</label>
        <textarea id="copy-body" :data-testid="TESTIDS.copyBody" :value="text.email_body" rows="8" readonly />
      </div>
    </template>

    <p v-else-if="!hasSegment" class="muted">The copy is written once the audience is ready.</p>
    <p v-else-if="!failure" class="muted">No copy yet.</p>
  </section>
</template>

<style scoped>
.field {
  display: grid;
  gap: var(--space-1);
}
.field-head {
  display: flex;
  justify-content: space-between;
  align-items: baseline;
  gap: var(--space-3);
}
.field-head span {
  font-size: 0.85rem;
}
.status,
.notice {
  margin: 0;
}
</style>
