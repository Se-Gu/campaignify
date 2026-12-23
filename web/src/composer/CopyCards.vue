<script setup lang="ts">
// The SMS and email copy, streamed in as the model writes it.
// The counters mirror the backend's measurement (copyMeasure.ts, pinned to the
// golden vectors): worst-case length with placeholders filled, in Unicode code
// points, plus the SMS encoding and parts. The server's validator decides what
// is valid; these numbers only give instant feedback.
//
// The fields are editable when the campaign is editable and nothing streams.
// An edit is a local draft; "Save copy" emits it and the parent sends the PUT,
// so the server's validator (the same one the model's output passes through)
// has the last word, and its 422 field errors are shown under each field.
import { computed, ref, watch } from 'vue'
import type { Content, ContentField, ErrorBody } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'
import { emptyText, type ContentStreamState, type ContentText } from './contentStream.ts'
import { measureContent, parseTemplate, placeholderIssues, type PlaceholderLengths } from './copyMeasure.ts'
import { COUNTER_EXPLANATION, counterView, encodingView } from './copyView.ts'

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
  /**
   * The longest real value per placeholder in the audience. The API does not
   * send it yet (reported as a contract gap), so it is optional: without it the
   * counters use the fallbacks only and say so.
   */
  placeholderLengths?: PlaceholderLengths | null
  /** a PUT …/content is in flight */
  saving?: boolean
  /** the last save's error; `fields` (paths sms, email_subject, email_body) show under each field */
  saveError?: ErrorBody | null
}>()
const emit = defineEmits<{
  generate: []
  cancel: []
  save: [content: Content]
  /** the marketer typed or discarded: the parent forgets the last save error */
  edit: []
  /** there are unsaved edits */
  dirty: [dirty: boolean]
}>()

const counterHelpId = 'copy-counter-help'
const FIELDS = ['sms', 'email_subject', 'email_body'] as const

/**
 * What the cards show: the live text while streaming; after content.error the
 * last attempt (the copy the human will fix); otherwise the saved copy. A
 * stream cut off or stopped saved nothing, so the saved copy shows again.
 */
const base = computed<ContentText | null>(() => {
  const s = props.stream
  if (s !== null && (props.streaming || s.error !== null)) return s.text
  return props.content
})

// The marketer's unsaved edits. It starts from whatever is shown (the saved
// copy, or the last attempt after generation_failed) on the first keystroke,
// and is dropped when a stream starts or the saved copy changes.
const draft = ref<ContentText | null>(null)
const text = computed<ContentText | null>(() => (props.streaming ? base.value : (draft.value ?? base.value)))

watch(
  () => (props.content === null ? null : JSON.stringify(props.content)),
  () => {
    draft.value = null
  },
)
watch(
  () => props.streaming,
  (on) => {
    if (on) draft.value = null
  },
)

const dirty = computed(() => {
  const d = draft.value
  if (d === null) return false
  const c = props.content
  return c === null || FIELDS.some((f) => d[f] !== c[f])
})
watch(dirty, (d) => emit('dirty', d))
// A save that ended without an error is saved: the draft has done its job, even
// when the server's answer equals the old copy (it may normalise whitespace).
watch(
  () => props.saving,
  (now, was) => {
    if (was && !now && !props.saveError) draft.value = null
  },
)

const canEdit = computed(() => props.editable && !props.streaming && !props.saving && hasText.value)

function onInput(field: ContentField, value: string) {
  draft.value = { ...(text.value ?? emptyText()), [field]: value }
  emit('edit')
}
function discard() {
  draft.value = null
  emit('edit')
}
function save() {
  if (!dirty.value || props.saving || text.value === null) return
  emit('save', { sms: text.value.sms, email_subject: text.value.email_subject, email_body: text.value.email_body })
}

/** The server's 422 field errors, by field; whatever else it said about the document as a whole. */
const saveFields = computed(() => {
  const out: Record<ContentField, string[]> = { sms: [], email_subject: [], email_body: [] }
  const rest: string[] = []
  for (const f of props.saveError?.fields ?? []) {
    if (f.path === 'sms' || f.path === 'email_subject' || f.path === 'email_body') out[f.path].push(f.message)
    else rest.push(f.path ? `${f.path}: ${f.message}` : f.message)
  }
  return { byField: out, rest }
})
/** A save error with no field detail (not_editable, 500, no connection). */
const saveFailure = computed(() => {
  const e = props.saveError
  return e && (e.fields ?? []).length === 0 ? e : null
})

/** The banner carries the regenerate action; the header button steps aside. */
const showStale = computed(() => props.copyStale && !props.streaming && hasText.value)

const streamError = computed(() => props.stream?.error ?? null)
const resets = computed(() => props.stream?.resets ?? [])
const lastReset = computed(() => resets.value.at(-1) ?? null)
const failure = computed(() => streamError.value ?? props.error)
const hasText = computed(() => {
  const t = text.value
  return t !== null && (t.sms !== '' || t.email_subject !== '' || t.email_body !== '')
})

const measurement = computed(() => measureContent(text.value ?? { sms: '', email_subject: '', email_body: '' }, props.placeholderLengths ?? {}))
const sms = computed(() => counterView(measurement.value.sms))
const subject = computed(() => counterView(measurement.value.email_subject))
const body = computed(() => counterView(measurement.value.email_body))
const encoding = computed(() => encodingView(measurement.value.sms_info))

/** Counts that rest on a guess: placeholders are present but the audience's lengths are not known. */
const approximate = computed(() => {
  if (props.placeholderLengths) return false
  const t = text.value
  if (t === null) return false
  return [t.sms, t.email_subject, t.email_body].some((f) => parseTemplate(f).pieces.some((p) => p.kind === 'placeholder'))
})

const issues = computed(() => {
  const t = text.value
  const out: Record<ContentField, string[]> = { sms: [], email_subject: [], email_body: [] }
  if (t === null) return out
  for (const f of ['sms', 'email_subject', 'email_body'] as const) {
    out[f] = placeholderIssues(t[f]).map((i) =>
      i.code === 'unknown_placeholder'
        ? `${i.text} is not a known placeholder. Use first_name, last_name or city.`
        : `${i.text} is not a valid placeholder. Write {{name}} or {{name|fallback}}.`,
    )
  }
  return out
})

/** Words reached the screen during the last stream. */
const streamedSomething = computed(() => {
  const t = props.stream?.text
  return t !== undefined && (t.sms !== '' || t.email_subject !== '' || t.email_body !== '')
})
/**
 * What the marketer is looking at after a failure, said plainly: either the
 * last attempt (a failed attempt is kept so it can be fixed by hand) or, when
 * the connection broke, the last saved copy. Nothing from a failed stream is saved.
 */
const failureNote = computed(() => {
  if (props.streaming || failure.value === null) return null
  if (streamError.value !== null && hasText.value)
    return 'The text below is the last attempt. It was not saved: edit it and save, or try again.'
  if (streamError.value === null && streamedSomething.value)
    return hasText.value
      ? 'The stream was cut off, so nothing from that attempt was saved. The text below is the last saved copy.'
      : 'The stream was cut off, so nothing from that attempt was saved.'
  return null
})
const failureTitle = computed(() => {
  if (streamError.value !== null) return 'Could not write valid copy'
  return streamedSomething.value ? 'The copy stream was interrupted' : 'Could not write the copy'
})

/** Writing, but nothing has arrived yet in this attempt. */
const waiting = computed(() => props.streaming && !hasText.value)
/** A repair attempt has just been cleared and is being rewritten. */
const repairing = computed(() => props.streaming && lastReset.value !== null)
const repairReasons = computed(() => lastReset.value?.errors.map((e) => e.message).join('; ') ?? '')
/** Finished after at least one repair: say so, so a changed text is not a surprise. */
const repaired = computed(() => !props.streaming && props.stream?.done != null && resets.value.length > 0)
const placeholder = computed(() => (repairing.value ? 'Rewriting…' : 'Waiting for the first words…'))
</script>

<template>
  <section class="card" aria-labelledby="copy-heading" :aria-busy="streaming">
    <div class="card-head">
      <h2 id="copy-heading">Message copy</h2>
      <div class="row">
        <p v-if="streaming" class="status" role="status" :data-testid="TESTIDS.copyStreaming">
          {{ repairing ? 'Repairing' : 'Writing' }}<template v-if="stream && stream.attempt > 1">{{ ' ' }}(attempt {{ stream.attempt }})</template>…
        </p>
        <button v-if="streaming" type="button" class="btn" @click="$emit('cancel')">Stop</button>
        <button
          v-else-if="editable && hasSegment && !showStale"
          type="button"
          class="btn"
          :data-testid="hasText ? TESTIDS.copyRegenerate : TESTIDS.copyGenerate"
          @click="$emit('generate')"
        >
          {{ hasText ? 'Regenerate copy' : 'Write copy' }}
        </button>
      </div>
    </div>

    <div v-if="showStale" class="notice notice-warn stale" role="status" :data-testid="TESTIDS.copyStaleBanner">
      <span>The audience changed after this copy was written. Check it still fits, or regenerate it.</span>
      <button
        v-if="editable && hasSegment"
        type="button"
        class="btn"
        :data-testid="TESTIDS.copyRegenerate"
        @click="$emit('generate')"
      >
        Regenerate copy
      </button>
    </div>

    <p v-if="repairing" class="notice notice-warn" data-repair="active">
      <strong>Repairing.</strong>{{ ' ' }}The draft before this one did not pass validation ({{ repairReasons }}), so it was
      cleared and is being rewritten.
    </p>
    <p v-else-if="repaired" class="notice notice-info" data-repair="done">
      This copy was fixed automatically after {{ resets.length }} failed {{ resets.length === 1 ? 'draft' : 'drafts' }}.
      Last problem: {{ lastReset?.errors.map((e) => e.message).join('; ') }}
    </p>

    <p v-if="approximate" class="muted note" data-approximate="true">
      Placeholder lengths for this audience are not loaded, so counts use fallback text only. The server checks the
      real worst case when you save.
    </p>

    <ErrorNotice
      v-if="failure && !streaming"
      :data-testid="TESTIDS.copyError"
      :error="failure"
      :title="failureTitle"
      :retry-label="editable && hasSegment ? 'Try again' : undefined"
      @retry="$emit('generate')"
    >
      <span v-if="failureNote" data-role="failure-note">{{ failureNote }}</span>
    </ErrorNotice>

    <template v-if="text && (hasText || streaming)">
      <p :id="counterHelpId" class="muted note" data-role="counter-help">{{ COUNTER_EXPLANATION }}</p>
      <div class="field">
        <div class="field-head">
          <label for="copy-sms">SMS</label>
          <span class="counter-wrap"
            ><span class="counter-label">Worst case</span>
          <span class="counter tabular" :class="{ over: sms.over }" :data-testid="TESTIDS.copySmsCounter">
            {{ sms.main }}<template v-if="sms.template"><span class="muted">{{ ' · ' + sms.template }}</span></template
            ><template v-if="sms.over">{{ ' · ' + sms.over }}</template>
          </span></span>
        </div>
        <textarea
          id="copy-sms"
          :data-testid="TESTIDS.copySms"
          :value="text.sms"
          :placeholder="waiting || (streaming && text.sms === '') ? placeholder : undefined"
          :aria-invalid="sms.over !== null || saveFields.byField.sms.length > 0"
          :aria-describedby="`copy-sms-info ${counterHelpId}`"
          rows="3"
          :readonly="!canEdit"
          @input="onInput('sms', ($event.target as HTMLTextAreaElement).value)"
        />
        <p id="copy-sms-info" class="muted note">
          <span
            class="chip"
            :class="{ 'chip-warn': encoding.warning !== null || encoding.multipart }"
            :data-testid="TESTIDS.copySmsEncoding"
            >{{ encoding.summary }}</span
          >
          <template v-if="encoding.warning">{{ ' ' + encoding.warning }}</template>
        </p>
        <p v-for="msg in issues.sms" :key="msg" class="issue">{{ msg }}</p>
        <p v-for="msg in saveFields.byField.sms" :key="msg" class="issue" data-field-error="sms">{{ msg }}</p>
      </div>
      <div class="field">
        <div class="field-head">
          <label for="copy-subject">Email subject</label>
          <span class="counter-wrap"
            ><span class="counter-label">Worst case</span>
          <span class="counter tabular" :class="{ over: subject.over }" :data-testid="TESTIDS.copySubjectCounter">
            {{ subject.main }}<template v-if="subject.template"><span class="muted">{{ ' · ' + subject.template }}</span></template
            ><template v-if="subject.over">{{ ' · ' + subject.over }}</template>
          </span></span>
        </div>
        <textarea
          id="copy-subject"
          :data-testid="TESTIDS.copySubject"
          :value="text.email_subject"
          :placeholder="streaming && text.email_subject === '' ? placeholder : undefined"
          :aria-invalid="subject.over !== null || saveFields.byField.email_subject.length > 0"
          rows="1"
          :aria-describedby="counterHelpId"
          :readonly="!canEdit"
          @input="onInput('email_subject', ($event.target as HTMLTextAreaElement).value)"
        />
        <p v-for="msg in issues.email_subject" :key="msg" class="issue">{{ msg }}</p>
        <p v-for="msg in saveFields.byField.email_subject" :key="msg" class="issue" data-field-error="email_subject">{{ msg }}</p>
      </div>
      <div class="field">
        <div class="field-head">
          <label for="copy-body">Email body</label>
          <span class="counter-wrap"
            ><span class="counter-label">Worst case</span>
          <span class="counter tabular" :class="{ over: body.over }">
            {{ body.main }}<template v-if="body.over">{{ ' · ' + body.over }}</template>
          </span></span>
        </div>
        <textarea
          id="copy-body"
          :data-testid="TESTIDS.copyBody"
          :value="text.email_body"
          :placeholder="streaming && text.email_body === '' ? placeholder : undefined"
          :aria-invalid="body.over !== null || saveFields.byField.email_body.length > 0"
          rows="8"
          :aria-describedby="counterHelpId"
          :readonly="!canEdit"
          @input="onInput('email_body', ($event.target as HTMLTextAreaElement).value)"
        />
        <p v-for="msg in issues.email_body" :key="msg" class="issue">{{ msg }}</p>
        <p v-for="msg in saveFields.byField.email_body" :key="msg" class="issue" data-field-error="email_body">{{ msg }}</p>
      </div>

      <p v-for="msg in saveFields.rest" :key="msg" class="issue" data-field-error="">{{ msg }}</p>
      <ErrorNotice v-if="saveFailure" :error="saveFailure" title="Could not save the copy" />

      <div v-if="editable && !streaming && hasText" class="row">
        <button
          type="button"
          class="btn btn-primary"
          :data-testid="TESTIDS.copySave"
          :disabled="!dirty || saving"
          :aria-busy="saving"
          @click="save"
        >
          {{ saving ? 'Saving…' : 'Save copy' }}
        </button>
        <button v-if="dirty && !saving" type="button" class="btn" @click="discard">Discard changes</button>
        <span v-if="dirty" class="muted note" role="status">
          Unsaved changes. The preview and approval use the saved copy.
        </span>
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
.status,
.notice {
  margin: 0;
}
.stale {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}
.note {
  margin: 0;
  font-size: 0.85rem;
}
.counter-wrap {
  display: inline-flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 0 var(--space-2);
  font-size: 0.85rem;
  color: var(--ink-soft);
}
.counter {
  font-size: inherit;
  color: var(--ink-soft);
}
.counter.over {
  color: var(--danger);
  font-weight: 600;
}
.notice-info {
  background: var(--accent-soft);
  color: var(--accent);
}
.chip {
  display: inline-block;
  padding: 1px var(--space-2);
  border-radius: 999px;
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}
.chip-warn {
  background: var(--warn-soft);
  color: var(--warn);
}
.issue {
  margin: 0;
  font-size: 0.85rem;
  color: var(--danger);
}
</style>
