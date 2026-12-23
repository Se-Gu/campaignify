<script setup lang="ts">
// The generated audience: its name, the rule as readable chips (labels from
// GET /api/segment-schema), the server's own wording of the rule (never the
// model's prose), who it reaches per channel after consent and who it leaves
// out, and how the brief was read.
//
// "Edit" opens the group builder in place of the readable rule. The builder
// owns the draft and its own checks; this card only embeds it through its
// contract (components/segment-builder/contract.ts): the parent sends the
// PUT, and passes `saving` and the 422 field errors back.
import { computed, nextTick, ref, watch } from 'vue'
import type { ChannelCounts, ErrorBody, Rule, SegmentResponse, SegmentSchema } from '../api/types.ts'
import SegmentBuilder from '../components/segment-builder/SegmentBuilder.vue'
import { TESTIDS } from '../testids.ts'
import ConfirmDialog from '../ui/ConfirmDialog.vue'
import ErrorNotice from '../ui/ErrorNotice.vue'
import { conditionSentence, describeRule } from './ruleView.ts'

const props = defineProps<{
  segment: SegmentResponse | null
  /** null while it loads or when it failed: the card then shows rule_text alone */
  schema: SegmentSchema | null
  loading: boolean
  error: ErrorBody | null
  /** regenerate and edit are not allowed after approval */
  editable: boolean
  /** something else is in flight (copy streaming or saving): regenerate and edit wait */
  busy?: boolean
  /** the group builder is open */
  editing?: boolean
  /** a PUT …/segment is in flight */
  saving?: boolean
  /** the last save's error; its `fields` go to the builder */
  saveError?: ErrorBody | null
  /** the builder's options are loading, or failed to load */
  schemaLoading?: boolean
  schemaError?: ErrorBody | null
}>()
const emit = defineEmits<{
  regenerate: []
  edit: []
  cancelEdit: []
  save: [rule: Rule]
  /** the builder's draft differs from the saved rule */
  dirty: [dirty: boolean]
}>()

// The builder reports unsaved changes; closing it then asks first.
const builderDirty = ref(false)
const card = ref<HTMLElement | null>(null)
watch(
  () => props.editing,
  async (open) => {
    if (!open) {
      confirmDiscard.value = false
      builderDirty.value = false
      emit('dirty', false)
      // The builder's buttons are gone: keep keyboard focus on the card.
      await nextTick()
      card.value?.querySelector<HTMLElement>('[data-action="edit-segment"]')?.focus()
    }
  },
)
function onDirty(d: boolean) {
  builderDirty.value = d
  emit('dirty', d)
}
// Closing a dirty builder asks first, in the page (an accessible dialog).
const confirmDiscard = ref(false)
function onCancel() {
  if (builderDirty.value) confirmDiscard.value = true
  else emit('cancelEdit')
}
function discardEdits() {
  confirmDiscard.value = false
  emit('cancelEdit')
}

const fieldErrors = computed(() => props.saveError?.fields ?? [])

const fmt = new Intl.NumberFormat('en')
const pct = (part: number, whole: number) => (whole === 0 ? 0 : (part / whole) * 100)

const ruleView = computed(() =>
  props.segment && props.schema ? describeRule(props.segment.rule, props.schema) : null,
)

interface Excluded {
  key: keyof ChannelCounts
  label: string
}
const EXCLUDED: readonly Excluded[] = [
  { key: 'no_consent', label: 'No consent' },
  { key: 'invalid_address', label: 'Invalid address' },
  { key: 'duplicate_address', label: 'Duplicate address' },
]

const channels = computed(() => {
  const c = props.segment?.counts
  if (!c) return []
  return (
    [
      { key: 'sms', label: 'SMS', noun: 'by SMS', testid: TESTIDS.segmentCountSms, counts: c.sms },
      { key: 'email', label: 'Email', noun: 'by email', testid: TESTIDS.segmentCountEmail, counts: c.email },
    ] as const
  ).map((ch) => ({
    ...ch,
    share: pct(ch.counts.reachable, c.matched),
    excluded: EXCLUDED.map((e) => ({ ...e, n: ch.counts[e.key], share: pct(ch.counts[e.key], c.matched) })),
  }))
})

/** Retrying cannot help once the campaign is no longer editable. */
const canRetry = computed(() => props.editable && props.error?.code !== 'not_editable')
</script>

<template>
  <section
    ref="card"
    class="card"
    :data-testid="TESTIDS.segmentCard"
    aria-labelledby="segment-heading"
    :aria-busy="loading"
  >
    <div class="card-head">
      <h2 id="segment-heading">Audience</h2>
      <div v-if="editable" class="row">
        <button
          v-if="segment && !editing"
          type="button"
          class="btn"
          data-action="edit-segment"
          :data-testid="TESTIDS.segmentEdit"
          :disabled="loading || busy"
          @click="$emit('edit')"
        >
          Edit
        </button>
        <button
          type="button"
          class="btn"
          :data-testid="TESTIDS.segmentRegenerate"
          :disabled="loading || busy || editing"
          @click="$emit('regenerate')"
        >
          {{ loading ? 'Generating…' : segment ? 'Regenerate' : 'Generate audience' }}
        </button>
      </div>
    </div>

    <p v-if="loading" class="status" role="status">Finding the audience for this brief…</p>

    <ErrorNotice
      v-else-if="error"
      :data-testid="TESTIDS.segmentError"
      :error="error"
      title="Could not build the audience"
      :retry-label="canRetry ? 'Try again' : undefined"
      @retry="$emit('regenerate')"
    >
      <span v-if="segment" class="muted">The audience below is unchanged.</span>
    </ErrorNotice>

    <div v-if="editing && segment" class="editor" data-editing="true">
      <p v-if="!schema && schemaLoading" class="status" role="status">Loading the audience options…</p>
      <ErrorNotice
        v-else-if="!schema"
        :error="schemaError ?? { code: 'internal', message: 'The audience options are not loaded.' }"
        title="Could not load the audience options"
        retry-label="Try again"
        @retry="$emit('edit')"
      >
        <button type="button" class="btn" @click="$emit('cancelEdit')">Close</button>
      </ErrorNotice>
      <SegmentBuilder
        v-else
        :schema="schema"
        :rule="segment.rule"
        :errors="fieldErrors"
        :saving="saving"
        :disabled="!editable"
        @save="emit('save', $event)"
        @cancel="onCancel"
        @dirty="onDirty"
      />
      <ErrorNotice
        v-if="saveError && fieldErrors.length === 0"
        :error="saveError"
        title="Could not save the audience"
      />
      <p v-if="saving" class="status" role="status">Saving and recounting the audience…</p>
    </div>

    <div v-if="segment" class="segment" :class="{ stale: loading || saving }">
      <div v-if="!editing" class="rule">
        <h3 :data-testid="TESTIDS.segmentName">{{ segment.rule.segment_name }}</h3>

        <!-- The joiners carry their own spaces so the rule reads as one sentence
             to a screen reader (flex layout drops them visually). -->
        <div v-if="ruleView" class="groups">
          <template v-for="(g, gi) in ruleView.groups" :key="gi">
            <span v-if="gi > 0" class="joiner joiner-groups">{{ ` ${ruleView.joiner} ` }}</span>
            <div class="group">
              <p v-if="ruleView.groups.length > 1" class="group-label">
                Group {{ gi + 1 }} · {{ g.logicLabel }}
              </p>
              <div class="chips">
                <template v-for="(c, ci) in g.conditions" :key="ci">
                  <span v-if="ci > 0" class="joiner" :class="{ quiet: g.joiner === 'AND' }">{{ ` ${g.joiner} ` }}</span>
                  <!-- One line on purpose: the spaces between the parts are the text's own. -->
                  <span class="chip" :data-type="c.type" :title="conditionSentence(c)"><span class="chip-field">{{ c.field }}</span> <span class="chip-cond"><span class="chip-op">{{ c.operator }}</span> <strong class="chip-value">{{ c.value }}</strong><template v-if="c.window">{{ ' ' }}<span class="chip-window">{{ c.window }}</span></template></span></span>
                </template>
              </div>
            </div>
          </template>
        </div>

        <p class="rule-text" :class="{ 'rule-text-only': !ruleView }">
          <span v-if="ruleView" class="muted">In words: </span>
          <span :data-testid="TESTIDS.segmentRuleText">{{ segment.rule_text }}</span>
        </p>
      </div>

      <div
        v-if="segment.counts.matched === 0"
        class="notice notice-warn"
        role="note"
      >
        No one matches this rule, so approving would send nothing. Try a broader brief and regenerate.
      </div>

      <div>
        <h3 class="counts-heading">Reach after consent</h3>
        <dl class="counts">
          <div class="count">
            <dt>Matched</dt>
            <dd class="big tabular" :data-testid="TESTIDS.segmentCountMatched">
              {{ fmt.format(segment.counts.matched) }}
            </dd>
            <dd class="muted small">people fit the rule</dd>
          </div>
          <div v-for="ch in channels" :key="ch.key" class="count" :data-channel="ch.key">
            <dt>{{ ch.label }} reachable</dt>
            <dd class="big tabular" :data-testid="ch.testid">{{ fmt.format(ch.counts.reachable) }}</dd>
            <dd class="muted small">
              <template v-if="ch.counts.reachable === 0 && segment.counts.matched > 0">
                Nobody here can be reached {{ ch.noun }}.
              </template>
              <template v-else>{{ Math.round(ch.share) }}% of matched</template>
            </dd>
            <dd class="excluded-wrap">
              <span class="muted">Left out:</span>
              <dl class="excluded">
                <div v-for="e in ch.excluded" :key="e.key" :data-excluded="e.key">
                  <dd class="tabular">{{ fmt.format(e.n) }}</dd>
                  <dt>{{ e.label.toLowerCase() }}</dt>
                </div>
              </dl>
            </dd>
          </div>
        </dl>
      </div>

      <div v-if="segment.rule.assumptions.length > 0" :data-testid="TESTIDS.segmentAssumptions">
        <h3>How the brief was read</h3>
        <ul class="list">
          <li v-for="(a, i) in segment.rule.assumptions" :key="i">{{ a }}</li>
        </ul>
      </div>
      <div
        v-if="segment.rule.unsupported.length > 0"
        class="notice notice-warn"
        role="note"
        :data-testid="TESTIDS.segmentUnsupported"
      >
        <h3>Not in the audience rule</h3>
        <p class="small">These parts of the brief cannot be expressed as a rule, so the audience ignores them:</p>
        <ul class="list">
          <li v-for="(u, i) in segment.rule.unsupported" :key="i">{{ u }}</li>
        </ul>
      </div>
    </div>

    <p v-else-if="!loading && !error" class="muted empty">
      No audience yet.<template v-if="editable"> Generate one from the brief.</template>
    </p>

    <ConfirmDialog
      :open="confirmDiscard"
      title="Discard your changes?"
      message="Your unsaved changes to the audience will be lost. The saved audience stays as it is."
      confirm-label="Discard changes"
      @confirm="discardEdits"
      @cancel="confirmDiscard = false"
    />
  </section>
</template>

<style scoped>
.editor {
  display: grid;
  gap: var(--space-3);
}
.segment {
  display: grid;
  gap: var(--space-4);
  transition: opacity 0.15s ease;
}
.segment.stale {
  opacity: 0.5;
}
.rule {
  display: grid;
  gap: var(--space-3);
}
.rule h3 {
  font-size: var(--text-base);
}
.groups {
  display: grid;
  gap: var(--space-2);
}
.group {
  display: grid;
  gap: var(--space-1);
}
.group-label {
  margin: 0;
  font-size: var(--text-sm);
  color: var(--ink-soft);
}
/* Conditions as rows: the field on the left, the condition on the right. */
.chips {
  display: grid;
  border-top: 1px solid var(--line);
}
.chip {
  display: flex;
  justify-content: space-between;
  align-items: baseline;
  gap: var(--space-4);
  padding: var(--space-2) 0;
  border-bottom: 1px solid var(--line);
}
.chip-field {
  flex: none;
}
.chip-cond {
  text-align: right;
}
.chip-op,
.chip-window {
  color: var(--ink-soft);
}
.chip-value {
  font-weight: 600;
}
.joiner {
  font-size: var(--text-xs);
  font-weight: 600;
  letter-spacing: 0.06em;
  color: var(--ink-soft);
  padding: var(--space-1) 0;
}
/* AND is the default reading of a list; only OR needs to be seen. Screen
   readers still hear every joiner. */
.joiner.quiet {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip-path: inset(50%);
  white-space: nowrap;
}
.joiner-groups {
  padding: var(--space-1) 0;
}
.rule-text {
  margin: 0;
  font-size: var(--text-sm);
  color: var(--ink-soft);
}
.rule-text-only {
  font-size: inherit;
  color: var(--ink);
}
.counts-heading {
  font-size: var(--text-base);
  margin-bottom: var(--space-2);
}
/* Reach as rows: label and number, the share under the number, and what was
   left out on one line below. */
.counts {
  margin: 0;
  border-top: 1px solid var(--line);
}
.count {
  display: grid;
  grid-template-columns: 1fr auto;
  column-gap: var(--space-4);
  row-gap: 2px;
  padding: var(--space-3) 0;
  border-bottom: 1px solid var(--line);
}
.count dt {
  grid-column: 1;
}
.count dd {
  margin: 0;
}
.count > .big {
  grid-column: 2;
  grid-row: 1;
  text-align: right;
}
.count > .small {
  grid-column: 2;
  text-align: right;
}
.big {
  font-size: var(--text-md);
  font-weight: 650;
}
.excluded-wrap {
  grid-column: 1 / -1;
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-2);
  font-size: var(--text-sm);
  margin-top: var(--space-1);
}
.excluded {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-3);
  color: var(--ink-soft);
}
.excluded > div {
  display: flex;
  gap: var(--space-1);
}
.excluded dd {
  margin: 0;
  color: var(--ink);
}
.small {
  font-size: var(--text-sm);
}
.notice p {
  margin: var(--space-1) 0 0;
}
.list {
  margin: var(--space-1) 0 0;
  padding-left: var(--space-5);
}
.empty {
  margin: 0;
}
</style>
