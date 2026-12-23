<script setup lang="ts">
// The saved copy as real recipients will get it: the server renders the
// templates for a few people from the audience (GET …/preview), so a name
// with a long city or a non-GSM letter shows up here, not after sending.
// Text only, never the server's html: the marketer reads what each person
// gets, and nothing from a user's data is injected as markup.
import { computed } from 'vue'
import type { ErrorBody, PreviewResponse, PreviewSMS } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'
import { counterView, encodingView } from './copyView.ts'

const props = defineProps<{
  preview: PreviewResponse | null
  /** the campaign version the preview was rendered for */
  version: number | null
  loading: boolean
  error: ErrorBody | null
  /** the campaign has an audience and valid copy to preview */
  hasCopy: boolean
}>()
defineEmits<{ retry: [] }>()

const summary = computed(() => {
  const m = props.preview?.measurement
  if (!m) return null
  const sms = counterView(m.sms)
  const subject = counterView(m.email_subject)
  return {
    sms: sms.main + (sms.over ? ` · ${sms.over}` : ''),
    subject: subject.main + (subject.over ? ` · ${subject.over}` : ''),
    encoding: encodingView(m.sms_info),
  }
})

function smsLine(s: PreviewSMS): string {
  const name = s.encoding === 'gsm7' ? 'GSM-7' : 'UCS-2'
  return `${s.length} characters · ${name} · ${s.parts === 1 ? '1 part' : `${s.parts} parts`}`
}
</script>

<template>
  <section
    class="card"
    :data-testid="TESTIDS.previewPanel"
    aria-labelledby="preview-heading"
    :aria-busy="loading"
  >
    <div class="card-head">
      <h2 id="preview-heading">Preview</h2>
      <span v-if="preview && version !== null" class="muted small tabular">Version {{ version }}</span>
    </div>

    <p v-if="!hasCopy" class="muted empty">
      The preview appears once the audience and the copy are ready.
    </p>

    <template v-else>
      <p v-if="loading && !preview" class="status" role="status">Rendering the preview…</p>

      <ErrorNotice
        v-if="error && !loading"
        :error="error"
        title="Could not render the preview"
        retry-label="Try again"
        @retry="$emit('retry')"
      />

      <p v-else-if="preview && preview.samples.length === 0" class="muted empty">
        Nobody in this audience can be reached on either channel, so there is nothing to preview.
      </p>

      <template v-else-if="preview">
        <p v-if="loading" class="status" role="status">Refreshing the preview…</p>
        <div class="samples" :class="{ stale: loading }">
          <article
            v-for="s in preview.samples"
            :key="s.user_id"
            class="sample"
            :data-testid="TESTIDS.previewSample"
          >
            <header class="who">
              <strong>{{ s.name }}</strong>
              <span class="muted small">{{ s.city }}</span>
            </header>

            <div class="msg" data-channel="sms">
              <h3>SMS</h3>
              <template v-if="s.sms">
                <p class="bubble">{{ s.sms.text }}</p>
                <p class="muted small tabular">{{ smsLine(s.sms) }}</p>
              </template>
              <p v-else class="muted small">Not reachable by SMS: no consent or no valid number.</p>
            </div>

            <div class="msg" data-channel="email">
              <h3>Email</h3>
              <template v-if="s.email">
                <p class="subject">{{ s.email.subject }}</p>
                <p class="muted small tabular">Subject: {{ s.email.subject_length }} characters</p>
                <p class="body">{{ s.email.body }}</p>
              </template>
              <p v-else class="muted small">Not reachable by email: no consent or no valid address.</p>
            </div>
          </article>
        </div>

        <p v-if="summary" class="muted small tabular worst" data-testid="preview-worst-case">
          Worst case across the audience: SMS {{ summary.sms }}, subject {{ summary.subject }},
          {{ summary.encoding.summary }}.
        </p>
      </template>
    </template>
  </section>
</template>

<style scoped>
.small {
  font-size: 0.8rem;
}
.empty {
  margin: 0;
}
.samples {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(260px, 100%), 1fr));
  gap: var(--space-3);
  transition: opacity 0.15s ease;
}
.samples.stale {
  opacity: 0.5;
}
.sample {
  border: 1px solid var(--line);
  border-radius: 8px;
  padding: var(--space-3) var(--space-4);
  display: grid;
  align-content: start;
  gap: var(--space-3);
}
.who {
  display: flex;
  justify-content: space-between;
  align-items: baseline;
  gap: var(--space-2);
}
.msg {
  display: grid;
  gap: var(--space-1);
}
.msg p {
  margin: 0;
}
.bubble {
  background: var(--accent-soft);
  border-radius: 8px;
  padding: var(--space-2) var(--space-3);
  overflow-wrap: anywhere;
}
.subject {
  font-weight: 600;
  overflow-wrap: anywhere;
}
.body {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  border-left: 3px solid var(--line);
  padding-left: var(--space-3);
}
.worst {
  margin: 0;
}
.status {
  margin: 0;
}
</style>
