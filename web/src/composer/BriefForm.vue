<script setup lang="ts">
// The brief box on the home page: write a brief (or start from an example),
// create the campaign, and move to it while the audience is generated.
import { ArrowRight, ChevronDown, FileText } from '@lucide/vue'
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'
import { EXAMPLES } from './examples.ts'
import { useComposer } from './store.ts'

const BRIEF_LIMIT = 2000


const composer = useComposer()
const s = composer.state
const router = useRouter()

const brief = ref('')
const input = ref<HTMLTextAreaElement | null>(null)
const length = computed(() => [...brief.value.trim()].length)
const valid = computed(() => length.value > 0 && length.value <= BRIEF_LIMIT)
const nearLimit = computed(() => length.value > BRIEF_LIMIT * 0.9)

function useExample(e: Event) {
  const select = e.target as HTMLSelectElement
  const picked = EXAMPLES[Number(select.value)]
  select.value = ''
  if (picked === undefined) return
  brief.value = picked.brief
  input.value?.focus()
}

async function submit() {
  if (!valid.value || s.create.loading) return
  const id = await composer.submitBrief(brief.value.trim())
  if (id !== null) await router.push({ name: 'campaign', params: { id } })
}

function onKeydown(e: KeyboardEvent) {
  // Cmd/Ctrl+Enter sends, as in most editors; Enter alone is a new line.
  if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
    e.preventDefault()
    void submit()
  }
}

defineExpose({ focus: () => input.value?.focus() })
</script>

<template>
  <form class="brief-box" :data-testid="TESTIDS.newCampaign" @submit.prevent="submit">
    <label for="brief" class="sr-only">Campaign brief: what should this campaign do, and for whom?</label>
    <textarea
      id="brief"
      ref="input"
      v-model="brief"
      :data-testid="TESTIDS.briefInput"
      rows="3"
      placeholder="Describe who to reach and what to offer, e.g. 20% off for people in İstanbul who added to cart in the last 30 days but didn't buy."
      :disabled="s.create.loading"
      :aria-invalid="length > BRIEF_LIMIT"
      aria-describedby="brief-count"
      @keydown="onKeydown"
    />
    <ErrorNotice
      v-if="s.create.error"
      :error="s.create.error"
      title="Could not create the campaign"
      retry-label="Try again"
      @retry="submit"
    />
    <div class="bar">
      <div class="example">
        <FileText :size="18" aria-hidden="true" />
        <span aria-hidden="true">Use example</span>
        <ChevronDown :size="16" aria-hidden="true" />
        <select aria-label="Use an example brief" :disabled="s.create.loading" @change="useExample">
          <option value="" selected disabled hidden>Use example</option>
          <option v-for="(e, i) in EXAMPLES" :key="e.label" :value="i">{{ e.label }}</option>
        </select>
      </div>
      <span id="brief-count" class="count tabular" :class="{ shown: nearLimit, over: length > BRIEF_LIMIT }">
        {{ length }} / {{ BRIEF_LIMIT }}
      </span>
      <button
        type="submit"
        class="btn btn-primary btn-lg"
        :data-testid="TESTIDS.briefSubmit"
        :disabled="!valid || s.create.loading"
      >
        {{ s.create.loading ? 'Creating…' : 'Generate draft' }}
        <ArrowRight v-if="!s.create.loading" :size="20" aria-hidden="true" />
      </button>
    </div>
  </form>
</template>

<style scoped>
.brief-box {
  border: 1px solid var(--line-strong);
  border-radius: var(--radius);
  background: var(--surface);
  padding: var(--space-4) var(--space-4) var(--space-4) var(--space-5);
  display: grid;
  gap: var(--space-3);
}
.brief-box:focus-within {
  border-color: var(--ink-soft);
}
textarea {
  border: 0;
  padding: var(--space-1) 0 0;
  font-size: var(--text-md);
  line-height: 1.55;
  min-height: calc(3 * 1.55em + var(--space-1));
  resize: none;
  field-sizing: content;
  max-height: 40vh;
}
textarea:focus-visible {
  outline: none;
}
textarea::placeholder {
  color: var(--ink-soft);
}
.bar {
  display: flex;
  align-items: center;
  gap: var(--space-4);
}
.example {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  color: var(--ink-soft);
}
.example:hover {
  color: var(--ink);
}
/* The native select sits on top, invisible: keyboard, screen readers and
   touch get the platform's own picker. */
.example select {
  position: absolute;
  inset: 0;
  opacity: 0;
  cursor: pointer;
  font: inherit;
}
.example:focus-within {
  outline: 2px solid var(--focus);
  outline-offset: 4px;
  border-radius: 4px;
}
.count {
  margin-left: auto;
  font-size: var(--text-sm);
  color: var(--ink-soft);
  visibility: hidden;
}
.count.shown {
  visibility: visible;
}
.count.over {
  color: var(--danger);
  font-weight: 600;
}
@media (max-width: 520px) {
  .brief-box {
    padding: var(--space-3);
  }
  .bar {
    flex-wrap: wrap;
  }
  .bar .btn {
    width: 100%;
  }
}
</style>
