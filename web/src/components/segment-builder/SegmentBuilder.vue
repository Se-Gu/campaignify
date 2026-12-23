<script setup lang="ts">
// The group builder (architecture §10, D12): edits a local draft of the rule
// with options taken only from the schema, mirrors the backend's validation
// for instant feedback, and emits `save` with the whole rule only when the
// mirror finds nothing. The flow owns the request (see contract.ts).
import { computed, nextTick, ref, useId, watch } from 'vue'
import type { Condition, FieldError } from '../../api/types.ts'
import { TESTIDS } from '../../testids.ts'
import BuilderErrors from './BuilderErrors.vue'
import type { SegmentBuilderEmits, SegmentBuilderProps } from './contract.ts'
import { canon, clone, newCondition, toRule, type BuilderError } from './draft.ts'
import { validateRule, type LooseCondition, type LooseRule } from './mirror.ts'

const props = defineProps<SegmentBuilderProps>()
const emit = defineEmits<SegmentBuilderEmits>()

const uid = useId()
const root = ref<HTMLElement | null>(null)
const summary = ref<HTMLElement | null>(null)

// ---- the draft ----
// Reset whenever the `rule` prop changes (a saved or regenerated segment).
const draft = ref<LooseRule>(clone(props.rule))
const attempted = ref(false)
watch(
  () => props.rule,
  (rule) => {
    draft.value = clone(rule)
    attempted.value = false
  },
)

const isDirty = computed(() => canon(draft.value) !== canon(props.rule))
watch(isDirty, (d) => emit('dirty', d))

const lim = computed(() => props.schema.limits)
const locked = computed(() => props.disabled === true || props.saving === true)
const textAttrs = computed(() => props.schema.attributes.filter((a) => a.type === 'attribute_text'))
const numberAttrs = computed(() => props.schema.attributes.filter((a) => a.type === 'attribute_number'))
const nameLength = computed(() => [...(draft.value.segment_name ?? '')].length)

// ---- errors: the mirror's, and the server's until the draft moves on ----
const localErrors = computed(() => validateRule(draft.value, props.schema))

// The server's errors describe the draft that was saved. Once the draft
// differs from the one they arrived with, their paths may no longer apply.
const serverBasis = ref('')
watch(
  () => props.errors,
  () => {
    serverBasis.value = canon(draft.value)
  },
  { immediate: true },
)
const serverErrors = computed<FieldError[]>(() =>
  props.errors && props.errors.length > 0 && serverBasis.value === canon(draft.value) ? props.errors : [],
)

const allErrors = computed<BuilderError[]>(() => {
  const seen = new Set<string>()
  const out: BuilderError[] = []
  const take = (list: FieldError[], source: BuilderError['source']) => {
    for (const e of list) {
      const key = `${e.path}|${e.code}`
      if (seen.has(key)) continue
      seen.add(key)
      out.push({ ...e, source })
    }
  }
  take(serverErrors.value, 'server')
  take(localErrors.value, 'local')
  return out
})

// Each error goes where its path points; a path with no place in the draft
// (or none at all) lands in `general`, so nothing is hidden.
const COND_PATH = /^groups\[(\d+)\]\.conditions\[(\d+)\](\.|$)/
const GROUP_PATH = /^groups\[(\d+)\](\.|$)/
const placed = computed(() => {
  const name: BuilderError[] = []
  const groupsOp: BuilderError[] = []
  const general: BuilderError[] = []
  const byGroup = new Map<number, BuilderError[]>()
  const byCond = new Map<string, BuilderError[]>()
  const push = <K>(m: Map<K, BuilderError[]>, k: K, e: BuilderError) => m.set(k, [...(m.get(k) ?? []), e])
  for (const e of allErrors.value) {
    const c = COND_PATH.exec(e.path)
    const g = GROUP_PATH.exec(e.path)
    if (e.path === 'segment_name') name.push(e)
    else if (e.path === 'groups_operator') groupsOp.push(e)
    else if (c && draft.value.groups[Number(c[1])]?.conditions[Number(c[2])]) push(byCond, `${c[1]}.${c[2]}`, e)
    else if (g && !c && draft.value.groups[Number(g[1])]) push(byGroup, Number(g[1]), e)
    else general.push(e)
  }
  return { name, groupsOp, general, byGroup, byCond }
})
const condErrors = (gi: number, ci: number) => placed.value.byCond.get(`${gi}.${ci}`) ?? []
const groupErrors = (gi: number) => placed.value.byGroup.get(gi) ?? []

/** Does an error sit on this field (or on one of its values)? */
function bad(gi: number, ci: number, field: string): boolean {
  const p = `groups[${gi}].conditions[${ci}].${field}`
  return condErrors(gi, ci).some((e) => e.path === p || e.path.startsWith(`${p}[`))
}
const badValue = (gi: number, ci: number, vi: number) =>
  condErrors(gi, ci).some((e) => e.path === `groups[${gi}].conditions[${ci}].values[${vi}]`)

// ---- ids ----
const cid = (gi: number, ci: number, part: string) => `${uid}-g${gi}-c${ci}-${part}`
const gid = (gi: number, part: string) => `${uid}-g${gi}-${part}`

// ---- editing ----
async function focusSoon(selector: string) {
  await nextTick()
  root.value?.querySelector<HTMLElement>(selector)?.focus()
}
const condSelector = (gi: number, ci: number) =>
  `[data-group-index="${gi}"] [data-condition-index="${ci}"] select, [data-group-index="${gi}"] [data-condition-index="${ci}"] input`

const canAddGroup = computed(() => draft.value.groups.length < lim.value.max_groups)
function addGroup() {
  if (locked.value || !canAddGroup.value) return
  draft.value.groups.push({ operator: 'and', conditions: [newCondition(props.schema, 'attribute_text')] })
  void focusSoon(condSelector(draft.value.groups.length - 1, 0))
}
function removeGroup(gi: number) {
  if (locked.value || draft.value.groups.length <= 1) return
  draft.value.groups.splice(gi, 1)
  void focusSoon(`[data-testid="${TESTIDS.builderAddGroup}"]`)
}

const canAddCondition = (gi: number) =>
  (draft.value.groups[gi]?.conditions.length ?? 0) < lim.value.max_conditions_per_group
function addCondition(gi: number) {
  const g = draft.value.groups[gi]
  if (locked.value || !g || !canAddCondition(gi)) return
  g.conditions.push(newCondition(props.schema, 'attribute_text'))
  void focusSoon(condSelector(gi, g.conditions.length - 1))
}
function removeCondition(gi: number, ci: number) {
  const g = draft.value.groups[gi]
  if (locked.value || !g || g.conditions.length <= 1) return
  g.conditions.splice(ci, 1)
  void focusSoon(condSelector(gi, Math.min(ci, g.conditions.length - 1)))
}

function setType(gi: number, ci: number, value: string) {
  const type = value as Condition['type']
  const g = draft.value.groups[gi]
  if (!g || g.conditions[ci]?.type === type) return
  g.conditions[ci] = newCondition(props.schema, type)
}
function setAttribute(cond: LooseCondition, name: string) {
  cond.attribute = name
  const a = props.schema.attributes.find((x) => x.name === name)
  if (!a) return
  if (cond.type === 'attribute_text') {
    const first = a.values?.[0]?.value
    cond.values = first === undefined ? [] : [first] // another attribute, other options
  } else if (cond.type === 'attribute_number' && typeof cond.value === 'number' && a.min !== undefined && a.max !== undefined) {
    cond.value = Math.min(Math.max(cond.value, a.min), a.max)
  }
}
function toggleValue(cond: LooseCondition, value: string, checked: boolean) {
  const values = cond.values ?? []
  if (checked) {
    if (!values.includes(value) && values.length < lim.value.max_values) cond.values = [...values, value]
  } else {
    cond.values = values.filter((v) => v !== value)
  }
}
const selected = (e: Event) => (e.target as HTMLSelectElement).value
const onToggle = (cond: LooseCondition, value: string, e: Event) =>
  toggleValue(cond, value, (e.target as HTMLInputElement).checked)

/** An empty box is "no value yet" (the mirror says required); anything else is the number typed. */
function setNumber(cond: LooseCondition, key: 'value' | 'count' | 'in_the_last_days', e: Event) {
  const raw = (e.target as HTMLInputElement).value.trim()
  cond[key] = raw === '' ? undefined : Number(raw)
}

/** The offered options plus any value the draft holds that the schema does not offer, so it can be unchecked. */
function valueOptions(cond: LooseCondition): { value: string; label: string; offered: boolean }[] {
  const offered = props.schema.attributes.find((a) => a.name === cond.attribute)?.values ?? []
  const extra = (cond.values ?? []).filter((v) => !offered.some((o) => o.value === v))
  return [
    ...offered.map((o) => ({ ...o, offered: true })),
    ...[...new Set(extra)].map((v) => ({ value: v, label: v, offered: false })),
  ]
}
const numberAttr = (cond: LooseCondition) => numberAttrs.value.find((a) => a.name === cond.attribute)
const joinerOf = (op: string | undefined) => (op === 'or' ? 'OR' : 'AND')

// ---- save ----
function onSave() {
  if (locked.value) return
  attempted.value = true
  if (localErrors.value.length > 0) {
    void nextTick(() => summary.value?.focus())
    return
  }
  emit('save', toRule(draft.value))
}
</script>

<template>
  <div ref="root" class="builder" :data-testid="TESTIDS.builder" :data-dirty="isDirty">
    <fieldset class="locked" :disabled="locked">
      <legend class="sr-only">Edit the audience rule</legend>

      <div class="field name-field">
        <label :for="`${uid}-name`">Segment name</label>
        <input
          :id="`${uid}-name`"
          v-model="draft.segment_name"
          type="text"
          autocomplete="off"
          :aria-invalid="placed.name.length > 0"
          :aria-describedby="`${uid}-name-hint`"
        />
        <p :id="`${uid}-name-hint`" class="hint tabular" :class="{ over: nameLength > lim.max_segment_name_length }">
          {{ nameLength }} / {{ lim.max_segment_name_length }}
        </p>
        <BuilderErrors :errors="placed.name" />
      </div>

      <div class="field operator-field">
        <label :for="`${uid}-groups-op`">The audience is people who match</label>
        <select :id="`${uid}-groups-op`" v-model="draft.groups_operator" :aria-invalid="placed.groupsOp.length > 0">
          <option v-for="o in schema.logic" :key="o.value" :value="o.value">{{ o.label }}</option>
        </select>
        <span class="hint">these groups</span>
        <BuilderErrors :errors="placed.groupsOp" />
      </div>

      <ol class="groups">
        <li
          v-for="(group, gi) in draft.groups"
          :key="gi"
          class="group"
          :data-testid="TESTIDS.builderGroup"
          :data-group-index="gi"
          :aria-labelledby="gid(gi, 'title')"
        >
          <p v-if="gi > 0" class="joiner joiner-groups" aria-hidden="true">{{ joinerOf(draft.groups_operator) }}</p>
          <div class="group-head">
            <h3 :id="gid(gi, 'title')">Group {{ gi + 1 }}</h3>
            <div class="field inline">
              <label :for="gid(gi, 'op')">Match</label>
              <select :id="gid(gi, 'op')" v-model="group.operator" :aria-invalid="groupErrors(gi).some((e) => e.path.endsWith('.operator'))">
                <option v-for="o in schema.logic" :key="o.value" :value="o.value">{{ o.label }}</option>
              </select>
              <span class="hint">these conditions</span>
            </div>
            <button
              type="button"
              class="btn btn-quiet"
              data-action="remove-group"
              :disabled="draft.groups.length <= 1"
              :aria-label="`Remove group ${gi + 1}`"
              @click="removeGroup(gi)"
            >
              Remove group
            </button>
          </div>
          <BuilderErrors :errors="groupErrors(gi)" />

          <ol class="conditions">
            <li
              v-for="(cond, ci) in group.conditions"
              :key="ci"
              class="condition"
              role="group"
              :aria-labelledby="cid(gi, ci, 'title')"
              :data-testid="TESTIDS.builderCondition"
              :data-condition-index="ci"
              :data-type="cond.type"
            >
              <div class="condition-head">
                <span :id="cid(gi, ci, 'title')" class="condition-title">
                  Condition {{ ci + 1 }}<span class="sr-only"> of group {{ gi + 1 }}</span>
                </span>
                <span v-if="ci > 0" class="joiner" aria-hidden="true">{{ joinerOf(group.operator) }}</span>
                <button
                  type="button"
                  class="btn btn-quiet"
                  :data-testid="TESTIDS.builderRemoveCondition"
                  :disabled="group.conditions.length <= 1"
                  :aria-label="`Remove condition ${ci + 1} of group ${gi + 1}`"
                  @click="removeCondition(gi, ci)"
                >
                  Remove
                </button>
              </div>

              <div class="controls">
                <div class="field">
                  <label :for="cid(gi, ci, 'type')">Kind</label>
                  <select
                    :id="cid(gi, ci, 'type')"
                    :value="cond.type"
                    :aria-invalid="bad(gi, ci, 'type')"
                    @change="setType(gi, ci, selected($event))"
                  >
                    <option v-for="o in schema.condition_types" :key="o.value" :value="o.value">{{ o.label }}</option>
                  </select>
                </div>

                <!-- text attribute: a field, "is one of / is none of", and a picker of the schema's values -->
                <template v-if="cond.type === 'attribute_text'">
                  <div class="field">
                    <label :for="cid(gi, ci, 'attribute')">Field</label>
                    <select
                      :id="cid(gi, ci, 'attribute')"
                      :value="cond.attribute"
                      :aria-invalid="bad(gi, ci, 'attribute')"
                      @change="setAttribute(cond, selected($event))"
                    >
                      <option v-for="a in textAttrs" :key="a.name" :value="a.name">{{ a.label }}</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'operator')">Is</label>
                    <select :id="cid(gi, ci, 'operator')" v-model="cond.operator" :aria-invalid="bad(gi, ci, 'operator')">
                      <option v-for="o in schema.text_operators" :key="o.value" :value="o.value">{{ o.label }}</option>
                    </select>
                  </div>
                  <fieldset class="values" :aria-invalid="bad(gi, ci, 'values')" :data-field="'values'">
                    <legend>
                      Values
                      <span class="hint tabular">{{ (cond.values ?? []).length }} of up to {{ lim.max_values }}</span>
                    </legend>
                    <label
                      v-for="(o, oi) in valueOptions(cond)"
                      :key="o.value"
                      class="value-option"
                      :class="{ invalid: !o.offered || badValue(gi, ci, (cond.values ?? []).indexOf(o.value)) }"
                    >
                      <input
                        type="checkbox"
                        :name="cid(gi, ci, 'values')"
                        :value="o.value"
                        :data-value-index="oi"
                        :checked="(cond.values ?? []).includes(o.value)"
                        :disabled="!(cond.values ?? []).includes(o.value) && (cond.values ?? []).length >= lim.max_values"
                        @change="onToggle(cond, o.value, $event)"
                      />
                      <span>{{ o.label }}<template v-if="!o.offered">{{ ' (not offered)' }}</template></span>
                    </label>
                  </fieldset>
                </template>

                <!-- number attribute: a field, a comparison and a number inside the schema's min and max -->
                <template v-else-if="cond.type === 'attribute_number'">
                  <div class="field">
                    <label :for="cid(gi, ci, 'attribute')">Field</label>
                    <select
                      :id="cid(gi, ci, 'attribute')"
                      :value="cond.attribute"
                      :aria-invalid="bad(gi, ci, 'attribute')"
                      @change="setAttribute(cond, selected($event))"
                    >
                      <option v-for="a in numberAttrs" :key="a.name" :value="a.name">{{ a.label }}</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'operator')">Is</label>
                    <select :id="cid(gi, ci, 'operator')" v-model="cond.operator" :aria-invalid="bad(gi, ci, 'operator')">
                      <option v-for="o in schema.compare_operators" :key="o.value" :value="o.value">{{ o.label }}</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'value')">Value</label>
                    <input
                      :id="cid(gi, ci, 'value')"
                      type="number"
                      inputmode="numeric"
                      step="1"
                      :min="numberAttr(cond)?.min"
                      :max="numberAttr(cond)?.max"
                      :value="cond.value ?? ''"
                      :aria-invalid="bad(gi, ci, 'value')"
                      :aria-describedby="cid(gi, ci, 'value-hint')"
                      @input="setNumber(cond, 'value', $event)"
                    />
                    <p v-if="numberAttr(cond)" :id="cid(gi, ci, 'value-hint')" class="hint tabular">
                      {{ numberAttr(cond)?.min }} to {{ numberAttr(cond)?.max }}
                    </p>
                  </div>
                </template>

                <!-- event: an event, a count comparison, a count and a window in days -->
                <template v-else-if="cond.type === 'event'">
                  <div class="field">
                    <label :for="cid(gi, ci, 'event')">Event</label>
                    <select :id="cid(gi, ci, 'event')" v-model="cond.event" :aria-invalid="bad(gi, ci, 'event')">
                      <option v-for="e in schema.events" :key="e.name" :value="e.name">{{ e.label }}</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'count_operator')">Happened</label>
                    <select
                      :id="cid(gi, ci, 'count_operator')"
                      v-model="cond.count_operator"
                      :aria-invalid="bad(gi, ci, 'count_operator')"
                    >
                      <option v-for="o in schema.compare_operators" :key="o.value" :value="o.value">{{ o.label }}</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'count')">Times</label>
                    <input
                      :id="cid(gi, ci, 'count')"
                      type="number"
                      inputmode="numeric"
                      step="1"
                      :min="lim.min_count"
                      :max="lim.max_count"
                      :value="cond.count ?? ''"
                      :aria-invalid="bad(gi, ci, 'count')"
                      :aria-describedby="cid(gi, ci, 'count-hint')"
                      @input="setNumber(cond, 'count', $event)"
                    />
                    <p :id="cid(gi, ci, 'count-hint')" class="hint tabular">{{ lim.min_count }} to {{ lim.max_count }}</p>
                  </div>
                  <div class="field">
                    <label :for="cid(gi, ci, 'days')">In the last (days)</label>
                    <input
                      :id="cid(gi, ci, 'days')"
                      type="number"
                      inputmode="numeric"
                      step="1"
                      :min="lim.min_days"
                      :max="lim.max_days"
                      :value="cond.in_the_last_days ?? ''"
                      :aria-invalid="bad(gi, ci, 'in_the_last_days')"
                      :aria-describedby="cid(gi, ci, 'days-hint')"
                      @input="setNumber(cond, 'in_the_last_days', $event)"
                    />
                    <p :id="cid(gi, ci, 'days-hint')" class="hint tabular">{{ lim.min_days }} to {{ lim.max_days }}</p>
                  </div>
                </template>
              </div>
              <BuilderErrors :errors="condErrors(gi, ci)" />
            </li>
          </ol>

          <div class="row group-foot">
            <button
              type="button"
              class="btn"
              :data-testid="TESTIDS.builderAddCondition"
              :disabled="!canAddCondition(gi)"
              :aria-label="`Add a condition to group ${gi + 1}`"
              @click="addCondition(gi)"
            >
              Add condition
            </button>
            <span class="hint tabular">{{ group.conditions.length }} of up to {{ lim.max_conditions_per_group }}</span>
          </div>
        </li>
      </ol>

      <div class="row">
        <button type="button" class="btn" :data-testid="TESTIDS.builderAddGroup" :disabled="!canAddGroup" @click="addGroup">
          Add group
        </button>
        <span class="hint tabular">{{ draft.groups.length }} of up to {{ lim.max_groups }} groups</span>
      </div>

      <BuilderErrors :errors="placed.general" />
    </fieldset>

    <div class="actions row">
      <p
        v-if="attempted && localErrors.length > 0"
        ref="summary"
        class="summary"
        role="alert"
        tabindex="-1"
      >
        {{ localErrors.length === 1 ? '1 problem' : `${localErrors.length} problems` }} to fix before saving.
      </p>
      <button
        type="button"
        class="btn btn-primary"
        :data-testid="TESTIDS.builderSave"
        :disabled="locked"
        @click="onSave"
      >
        {{ saving ? 'Saving…' : 'Save segment' }}
      </button>
      <button type="button" class="btn" data-action="cancel" @click="emit('cancel')">Cancel</button>
    </div>
  </div>
</template>

<style scoped>
.builder {
  display: grid;
  gap: var(--space-4);
}
.locked {
  border: 0;
  margin: 0;
  padding: 0;
  min-width: 0;
  display: grid;
  gap: var(--space-4);
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip-path: inset(50%);
  white-space: nowrap;
}
.field {
  display: grid;
  gap: var(--space-1);
  align-content: start;
}
.field label,
.values legend {
  font-size: 0.85rem;
  font-weight: 600;
}
.field.inline {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
.name-field {
  max-width: 36rem;
}
.operator-field {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}
.operator-field :deep(.errors) {
  flex-basis: 100%;
}
input[type='text'],
input[type='number'],
select {
  font: inherit;
  box-sizing: border-box;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--line);
  border-radius: 8px;
  background: var(--surface);
  color: inherit;
  max-width: 100%;
}
input[type='number'] {
  width: 8rem;
}
input:focus-visible,
select:focus-visible,
.value-option:focus-within {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}
[aria-invalid='true'] {
  border-color: var(--danger);
}
.hint {
  margin: 0;
  font-size: 0.8rem;
  color: var(--ink-soft);
}
.hint.over {
  color: var(--danger);
  font-weight: 600;
}
.groups,
.conditions {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--space-3);
}
.group {
  border: 1px solid var(--line);
  border-radius: var(--radius);
  padding: var(--space-4);
  display: grid;
  gap: var(--space-3);
}
.group-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
}
.group-head h3 {
  margin-right: auto;
}
.joiner {
  margin: 0;
  font-size: 0.75rem;
  font-weight: 700;
  letter-spacing: 0.04em;
  color: var(--ink-soft);
}
.condition {
  display: grid;
  gap: var(--space-2);
  padding: var(--space-3);
  border-radius: 8px;
  background: var(--accent-soft);
}
.condition-head {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}
.condition-title {
  font-size: 0.85rem;
  font-weight: 600;
}
.condition-head .btn {
  margin-left: auto;
}
.controls {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  gap: var(--space-3);
}
.values {
  flex: 1 1 100%;
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--line);
  border-radius: 8px;
  background: var(--surface);
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-4);
}
.values legend {
  padding: 0 var(--space-1);
}
.value-option {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: 400;
  border-radius: 4px;
}
.value-option.invalid {
  color: var(--danger);
}
.btn-quiet {
  padding: var(--space-1) var(--space-3);
  font-weight: 500;
}
.btn:focus-visible {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}
.group-foot {
  gap: var(--space-3);
}
.actions {
  justify-content: flex-end;
}
.summary {
  margin: 0 auto 0 0;
  color: var(--danger);
  font-weight: 600;
}
.summary:focus-visible {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}
</style>
