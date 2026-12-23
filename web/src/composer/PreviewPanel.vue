<script setup lang="ts">
// The saved copy as real recipients will get it: the server renders the
// templates for a few people from the audience (GET …/preview), so a name
// with a long city or a non-GSM letter shows up here, not after sending.
// Text only, never the server's html: the marketer reads what each person
// gets, and nothing from a user's data is injected as markup.
import { computed, ref, watch } from 'vue'
import type { ErrorBody, PreviewResponse, PreviewSMS } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'
import { counterView, encodingView } from './copyView.ts'

const props = withDefaults(
  defineProps<{
    preview: PreviewResponse | null
    /** the campaign version the preview was rendered for */
    version: number | null
    loading: boolean
    error: ErrorBody | null
    /** the campaign has an audience and valid copy to preview */
    hasCopy: boolean
    /** which message to show; the other stays in the page, hidden */
    channel?: 'email' | 'sms'
    /** the email at desktop or phone width */
    device?: 'desktop' | 'mobile'
  }>(),
  { channel: 'email', device: 'desktop' },
)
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

// One recipient at a time; the picker switches between them.
const selected = ref(0)
watch(
  () => props.preview?.samples.length ?? 0,
  (n) => {
    if (selected.value >= n) selected.value = 0
  },
)

function smsLine(s: PreviewSMS): string {
  const name = s.encoding === 'gsm7' ? 'GSM-7' : 'UCS-2'
  return `${s.length} characters · ${name} · ${s.parts === 1 ? '1 part' : `${s.parts} parts`}`
}
</script>

<template>
  <section class="preview" :data-testid="TESTIDS.previewPanel" aria-label="Preview" :aria-busy="loading">
    <p v-if="!hasCopy" class="muted empty">The preview appears once the audience and the copy are ready.</p>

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
        <div class="who-row">
          <span class="muted">Preview for</span>
          <div class="people" role="group" aria-label="Sample recipient">
            <button
              v-for="(p, i) in preview.samples"
              :key="p.user_id"
              type="button"
              class="person"
              :aria-pressed="i === selected"
              @click="selected = i"
            >
              {{ p.name }} <span class="muted">· {{ p.city }}</span>
            </button>
          </div>
          <span v-if="version !== null" class="muted small tabular version">
            <template v-if="loading">Refreshing…</template><template v-else>Version {{ version }}</template>
          </span>
        </div>

        <div class="samples" :class="{ stale: loading }">
          <article
            v-for="(p, i) in preview.samples"
            v-show="i === selected"
            :key="p.user_id"
            class="sample"
            :data-testid="TESTIDS.previewSample"
          >
            <div v-show="channel === 'email'" class="msg" data-channel="email">
              <div v-if="p.email" class="mail" :class="device">
                <dl class="mail-head">
                  <dt>To</dt>
                  <dd>{{ p.name }}</dd>
                  <dt>Subject</dt>
                  <dd class="subject">{{ p.email.subject }}</dd>
                </dl>
                <p class="body">{{ p.email.body }}</p>
              </div>
              <p v-if="p.email" class="muted small tabular meta">Subject: {{ p.email.subject_length }} characters</p>
              <p v-else class="muted unreachable">Not reachable by email: no consent or no valid address.</p>
            </div>

            <div v-show="channel === 'sms'" class="msg" data-channel="sms">
              <div v-if="p.sms" class="phone">
                <p class="bubble">{{ p.sms.text }}</p>
              </div>
              <p v-if="p.sms" class="muted small tabular meta">{{ smsLine(p.sms) }}</p>
              <p v-else class="muted unreachable">Not reachable by SMS: no consent or no valid number.</p>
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
.preview {
  display: grid;
  gap: var(--space-4);
  justify-items: center;
}
.preview > * {
  width: 100%;
  max-width: 720px;
}
.small {
  font-size: var(--text-sm);
}
.empty,
.status {
  margin: 0;
  text-align: center;
}
.who-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2) var(--space-3);
}
.people {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}
.person {
  font: inherit;
  font-size: var(--text-sm);
  padding: var(--space-1) var(--space-3);
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-sm);
  background: var(--surface);
  color: var(--ink);
  cursor: pointer;
}
.person[aria-pressed='true'] {
  border-color: var(--ink);
  box-shadow: inset 0 0 0 1px var(--ink);
}
.version {
  margin-left: auto;
}
.samples {
  transition: opacity 0.15s ease;
}
.samples.stale {
  opacity: 0.5;
}
.msg {
  display: grid;
  gap: var(--space-2);
  justify-items: center;
}
.msg p {
  margin: 0;
}

/* The email, as a message: white sheet, header rows, plain-text body. */
.mail {
  width: 100%;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--radius);
  padding: var(--space-5) var(--space-6) var(--space-6);
  transition: max-width 0.2s ease;
}
.mail.desktop {
  max-width: 720px;
}
.mail.mobile {
  max-width: 375px;
  padding: var(--space-4);
}
.mail-head {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-5);
  margin: 0 0 var(--space-5);
  padding-bottom: var(--space-4);
  border-bottom: 1px solid var(--line);
}
.mail-head dt {
  color: var(--ink-soft);
}
.mail-head dd {
  margin: 0;
  overflow-wrap: anywhere;
}
.subject {
  font-weight: 600;
}
.body {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: var(--text-md);
  line-height: 1.6;
}

/* The SMS, as a phone shows it. */
.phone {
  width: 100%;
  max-width: 375px;
  min-height: 240px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--radius);
  padding: var(--space-6) var(--space-4);
}
.bubble {
  max-width: 85%;
  background: var(--surface-sunken);
  border: 1px solid var(--line);
  border-radius: var(--radius) var(--radius) var(--radius) var(--radius-sm);
  padding: var(--space-2) var(--space-3);
  overflow-wrap: anywhere;
}
.meta,
.unreachable {
  text-align: center;
}
.unreachable {
  padding: var(--space-6) 0;
}
.worst {
  margin: 0;
  text-align: center;
}
</style>
