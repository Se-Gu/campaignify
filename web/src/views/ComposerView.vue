<script setup lang="ts">
// The composer: brief → audience → streamed copy → approve.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import type { Content, Rule } from '../api/types.ts'
import CopyCards from '../composer/CopyCards.vue'
import PreviewPanel from '../composer/PreviewPanel.vue'
import SegmentCard from '../composer/SegmentCard.vue'
import { useComposer } from '../composer/store.ts'
import { useSegmentSchema } from '../composer/segmentSchema.ts'
import { TESTIDS } from '../testids.ts'
import ConfirmDialog from '../ui/ConfirmDialog.vue'
import ErrorNotice from '../ui/ErrorNotice.vue'

const props = defineProps<{ id?: string }>()
const router = useRouter()
const composer = useComposer()
const s = composer.state
// Labels for the segment card's chips. Without them the card shows the
// server's rule_text, so a failed load costs readability, not correctness;
// it is tried again on the next visit to a campaign.
const segmentSchema = useSegmentSchema()

const BRIEF_LIMIT = 2000
const brief = ref('')
const briefLength = computed(() => [...brief.value.trim()].length)
const briefValid = computed(() => briefLength.value > 0 && briefLength.value <= BRIEF_LIMIT)

// Editing state that lives in the view: whether the group builder is open,
// and whether either editor holds changes that are not saved yet.
const editingSegment = ref(false)
const segmentDirty = ref(false)
const copyDirty = ref(false)

watch(
  () => props.id,
  (id) => {
    editingSegment.value = false
    segmentDirty.value = false
    copyDirty.value = false
    if (id === undefined) {
      composer.reset()
      brief.value = ''
    } else {
      void composer.loadCampaign(id)
      void segmentSchema.load()
    }
  },
  { immediate: true },
)

// Leaving the page disconnects a copy stream; the server then saves nothing.
onBeforeUnmount(() => composer.cancelContent())

async function submit() {
  if (!briefValid.value || s.create.loading) return
  const id = await composer.submitBrief(brief.value.trim())
  if (id !== null) await router.replace({ name: 'campaign', params: { id } })
}

const campaign = computed(() => s.campaign)
const editable = computed(
  () => campaign.value?.status === 'draft' || campaign.value?.status === 'ready',
)
// Approval closes the builder: the campaign can no longer change.
watch(editable, (e) => {
  if (!e) editingSegment.value = false
})
const approved = computed(
  () => campaign.value?.status === 'sending' || campaign.value?.status === 'completed',
)
// Approval is for what the marketer reviewed: the saved campaign. Unsaved
// edits would be left out of it, so they block it until saved or discarded.
const unsaved = computed(() => segmentDirty.value || copyDirty.value)
const saving = computed(() => s.segmentSave.loading || s.contentSave.loading)
const canApprove = computed(
  () =>
    campaign.value?.status === 'ready' &&
    !s.segment.loading &&
    !s.content.loading &&
    !saving.value &&
    !unsaved.value &&
    !s.approve.loading &&
    s.approve.result === null,
)
/** Something is in flight that the audience or copy editors must wait for. */
const segmentBusy = computed(() => s.content.loading || s.contentSave.loading || s.approve.loading)
const copyEditable = computed(
  () => editable.value && !s.segment.loading && !s.segmentSave.loading && !editingSegment.value,
)
const approveHint = computed(() => {
  const c = campaign.value
  if (!c?.segment) return 'Approval needs an audience and valid copy.'
  if (!c.content || s.content.loading) return 'Approval needs valid copy.'
  if (unsaved.value) return 'Save or discard your changes first: approval covers the saved version only.'
  const { sms, email } = c.segment.counts
  const n = new Intl.NumberFormat('en')
  return `Approving queues ${n.format(sms.reachable)} SMS and ${n.format(email.reachable)} emails. Nothing is sent before you approve.`
})

async function approve() {
  // The button is disabled while in flight, and the store ignores a second
  // call; the server's idempotent approval covers what the UI cannot.
  if (!canApprove.value) return
  // The version on the button is the one the marketer reviewed.
  const result = await composer.approve(campaign.value?.version)
  if (result !== null) {
    await router.push({ name: 'campaign-dashboard', params: { id: result.campaign_id } })
  }
}

// A version conflict is already handled by the store (it reloaded the campaign
// and listed what changed). Only when that reload failed is a reload offered.
function onApproveRetry() {
  if (s.approve.error?.code === 'version_conflict') reload()
  else void approve()
}
const approveRetryLabel = computed(() => {
  if (s.approve.conflict) return undefined // nothing to retry: review, then approve again
  return s.approve.error?.code === 'version_conflict' ? 'Reload the campaign' : 'Try again'
})

// ---- Audience editing ----

async function openBuilder() {
  editingSegment.value = true
  await segmentSchema.load()
}

async function saveSegment(rule: Rule) {
  if (await composer.saveSegment(rule)) {
    editingSegment.value = false
    segmentDirty.value = false
  }
}

function closeBuilder() {
  composer.clearSegmentSaveError()
  editingSegment.value = false
  segmentDirty.value = false
}

// ---- Copy editing ----

async function saveContent(content: Content) {
  await composer.saveContent(content)
}

// Writing new copy replaces what the marketer typed, so ask first.
const confirmRewrite = ref(false)
function generateCopy() {
  if (copyDirty.value) confirmRewrite.value = true
  else void composer.runContent()
}
function rewriteCopy() {
  confirmRewrite.value = false
  void composer.runContent()
}

// ---- Preview: the saved copy for real recipients, refreshed on every change
// to the audience or the copy (each bumps the version).
const previewKey = computed(() => {
  const c = campaign.value
  if (!c || !c.segment || !c.content || s.segment.loading || s.content.loading) return null
  return `${c.id}:${c.version}`
})
watch(
  previewKey,
  (key) => {
    if (key === null) composer.clearPreview()
    else void composer.loadPreview()
  },
  { immediate: true },
)

function reload() {
  if (props.id !== undefined) void composer.loadCampaign(props.id, true)
}
</script>

<template>
  <section class="stack">
    <h1>{{ id ? 'Campaign' : 'New campaign' }}</h1>

    <!-- New campaign: the brief -->
    <form v-if="!id" class="card" @submit.prevent="submit">
      <div class="card-head">
        <label for="brief">What should this campaign do, and for whom?</label>
        <span class="muted tabular" :class="{ over: briefLength > BRIEF_LIMIT }">
          {{ briefLength }} / {{ BRIEF_LIMIT }}
        </span>
      </div>
      <textarea
        id="brief"
        v-model="brief"
        :data-testid="TESTIDS.briefInput"
        rows="5"
        placeholder="e.g. 20% off for people in İstanbul who added to cart in the last 30 days but did not buy"
        :disabled="s.create.loading"
      />
      <ErrorNotice
        v-if="s.create.error"
        :error="s.create.error"
        title="Could not create the campaign"
        retry-label="Try again"
        @retry="submit"
      />
      <div class="row">
        <button
          type="submit"
          class="btn btn-primary"
          :data-testid="TESTIDS.briefSubmit"
          :disabled="!briefValid || s.create.loading"
        >
          {{ s.create.loading ? 'Creating…' : 'Build audience and copy' }}
        </button>
      </div>
    </form>

    <!-- Existing campaign -->
    <template v-else>
      <p v-if="s.load.loading && !campaign" class="status" role="status">Loading the campaign…</p>
      <ErrorNotice
        v-else-if="s.load.error && !campaign"
        :error="s.load.error"
        title="Could not load the campaign"
        retry-label="Try again"
        @retry="reload"
      >
        <RouterLink to="/">Back to campaigns</RouterLink>
      </ErrorNotice>

      <template v-else-if="campaign">
        <section class="card" aria-labelledby="brief-heading">
          <h2 id="brief-heading">Brief</h2>
          <p class="brief">{{ campaign.brief }}</p>
        </section>

        <SegmentCard
          :segment="campaign.segment"
          :schema="segmentSchema.state.schema"
          :loading="s.segment.loading"
          :error="s.segment.error"
          :editable="editable"
          :busy="segmentBusy"
          :editing="editingSegment"
          :saving="s.segmentSave.loading"
          :save-error="s.segmentSave.error"
          :schema-loading="segmentSchema.state.loading"
          :schema-error="segmentSchema.state.error"
          @regenerate="composer.runSegment()"
          @edit="openBuilder"
          @cancel-edit="closeBuilder"
          @save="saveSegment"
          @dirty="segmentDirty = $event"
        />

        <CopyCards
          :content="campaign.content"
          :stream="s.content.stream"
          :streaming="s.content.loading"
          :error="s.content.error"
          :copy-stale="campaign.copy_stale"
          :has-segment="campaign.segment !== null"
          :placeholder-lengths="campaign.segment?.placeholder_lengths ?? null"
          :editable="copyEditable"
          :saving="s.contentSave.loading"
          :save-error="s.contentSave.error"
          @generate="generateCopy"
          @cancel="composer.cancelContent()"
          @save="saveContent"
          @edit="composer.clearContentSaveError()"
          @dirty="copyDirty = $event"
        />

        <PreviewPanel
          :preview="s.preview.data"
          :version="s.preview.version"
          :loading="s.preview.loading"
          :error="s.preview.error"
          :has-copy="campaign.segment !== null && campaign.content !== null"
          @retry="composer.loadPreview()"
        />

        <section class="card" aria-labelledby="approve-heading">
          <h2 id="approve-heading">Approve</h2>
          <template v-if="approved">
            <p>This campaign was approved and is {{ campaign.status }}.</p>
            <div class="row">
              <RouterLink :to="{ name: 'campaign-dashboard', params: { id: campaign.id } }">
                See delivery
              </RouterLink>
            </div>
          </template>
          <template v-else>
            <p class="muted">{{ approveHint }}</p>
            <ErrorNotice
              v-if="s.approve.error"
              :data-testid="TESTIDS.approveError"
              :error="s.approve.error"
              :title="s.approve.conflict ? 'Not approved: the campaign changed' : 'Not approved'"
              :retry-label="approveRetryLabel"
              @retry="onApproveRetry"
            >
              <div v-if="s.approve.conflict" class="conflict" data-conflict="true">
                <p>
                  You approved version {{ s.approve.conflict.reviewed }}, but the campaign is now at version
                  {{ s.approve.conflict.current }}. Nothing was sent. The page shows the current version; what
                  changed:
                </p>
                <ul>
                  <li v-for="c in s.approve.conflict.changes" :key="c">{{ c }}</li>
                </ul>
                <p>Review it, then approve again.</p>
              </div>
            </ErrorNotice>
            <div class="row">
              <button
                type="button"
                class="btn btn-primary"
                :data-testid="TESTIDS.approveButton"
                :disabled="!canApprove"
                :aria-busy="s.approve.loading"
                @click="approve"
              >
                {{ s.approve.loading ? 'Approving…' : `Approve version ${campaign.version} and send` }}
              </button>
            </div>
          </template>
        </section>

        <ConfirmDialog
          :open="confirmRewrite"
          title="Write new copy?"
          message="Writing new copy replaces the SMS and email text and discards your unsaved edits."
          confirm-label="Discard edits and write new copy"
          cancel-label="Keep my edits"
          @confirm="rewriteCopy"
          @cancel="confirmRewrite = false"
        />
      </template>
    </template>
  </section>
</template>

<style scoped>
.brief {
  margin: 0;
  white-space: pre-wrap;
}
.over {
  color: var(--danger);
}
.conflict {
  flex: 1 1 100%;
  color: var(--ink);
}
.conflict p {
  margin: 0 0 var(--space-1);
}
.conflict ul {
  margin: 0 0 var(--space-2);
  padding-left: var(--space-5);
}
</style>
