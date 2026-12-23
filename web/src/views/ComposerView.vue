<script setup lang="ts">
// The review page: brief and audience on the left, the copy (streamed,
// edited, previewed) on the right, approval in the bar at the bottom.
import { ArrowLeft, Mail, MessageSquare, Monitor, Pencil, Smartphone } from '@lucide/vue'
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

const props = defineProps<{ id: string }>()
const router = useRouter()
const composer = useComposer()
const s = composer.state
// Labels for the segment card's chips. Without them the card shows the
// server's rule_text, so a failed load costs readability, not correctness;
// it is tried again on the next visit to a campaign.
const segmentSchema = useSegmentSchema()

// Editing state that lives in the view: whether the group builder is open,
// and whether either editor holds changes that are not saved yet.
const editingSegment = ref(false)
const segmentDirty = ref(false)
const copyDirty = ref(false)
// The right column: which channel the preview shows, at which width, and
// whether the marketer asked for the editor.
const channelTab = ref<'email' | 'sms'>('email')
const device = ref<'desktop' | 'mobile'>('desktop')
const editingCopy = ref(false)

watch(
  () => props.id,
  (id) => {
    editingSegment.value = false
    segmentDirty.value = false
    copyDirty.value = false
    editingCopy.value = false
    void composer.loadCampaign(id)
    void segmentSchema.load()
  },
  { immediate: true },
)

// Leaving the page disconnects a copy stream; the server then saves nothing.
onBeforeUnmount(() => composer.cancelContent())

const campaign = computed(() => s.campaign)
/**
 * The editor replaces the preview while copy is being written, when there is
 * none or it no longer fits the audience, while edits are unsaved or failed,
 * and when the marketer asks for it. Otherwise the preview is what to review.
 */
const showEditor = computed(() => {
  const c = campaign.value
  return (
    editingCopy.value ||
    s.content.loading ||
    !c?.content ||
    c.copy_stale ||
    copyDirty.value ||
    s.content.error !== null ||
    s.contentSave.error !== null
  )
})
/** Why the editor is showing instead of the preview. */
const editorHint = computed(() => {
  const c = campaign.value
  if (s.content.loading) return 'Writing the copy…'
  if (!c?.content) return 'The preview appears once there is copy.'
  if (c.copy_stale) return 'The audience changed: check the copy, then save or regenerate it.'
  if (copyDirty.value) return 'Unsaved changes: save them to preview and approve.'
  return ''
})
const STATUS_LABEL = { draft: 'Draft', ready: 'Ready to approve', sending: 'Sending', completed: 'Completed' } as const
const fmtCount = (n: number) => new Intl.NumberFormat('en').format(n)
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
  return 'Nothing is sent before you approve.'
})
/** What approval queues, e.g. "54 SMS · 71 emails". */
const approveCounts = computed(() => {
  const seg = campaign.value?.segment
  if (!seg || approved.value) return null
  const { sms, email } = seg.counts
  return `${fmtCount(sms.reachable)} SMS · ${fmtCount(email.reachable)} ${email.reachable === 1 ? 'email' : 'emails'}`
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
  void composer.loadCampaign(props.id, true)
}
</script>

<template>
  <p v-if="s.load.loading && !campaign" class="status page-state" role="status">Loading the campaign…</p>
  <div v-else-if="s.load.error && !campaign" class="page-state">
    <ErrorNotice :error="s.load.error" title="Could not load the campaign" retry-label="Try again" @retry="reload">
      <RouterLink to="/">Back to campaigns</RouterLink>
    </ErrorNotice>
  </div>

  <div v-else-if="campaign" class="review">
    <!-- Left: what the campaign is and who it reaches. -->
    <div class="details">
      <div class="title-row">
        <h1>Review campaign</h1>
        <span class="state" :data-state="campaign.status">{{ STATUS_LABEL[campaign.status] }}</span>
      </div>

      <section class="block" aria-labelledby="brief-heading">
        <h2 id="brief-heading">Campaign brief</h2>
        <p class="brief">{{ campaign.brief }}</p>
      </section>

      <div class="block">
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
      </div>
    </div>

    <!-- Right: the messages, as written or as received. -->
    <div class="messages">
      <div class="toolbar">
        <button
          v-if="showEditor && editingCopy && !copyDirty && !s.content.loading && campaign.content && !campaign.copy_stale"
          type="button"
          class="btn"
          @click="editingCopy = false"
        >
          <ArrowLeft :size="16" aria-hidden="true" /> Back to preview
        </button>
        <span v-else-if="showEditor" class="muted">{{ editorHint }}</span>
        <div v-show="!showEditor" class="tabs" role="tablist" aria-label="Channel to preview">
          <button
            id="tab-email"
            type="button"
            role="tab"
            :aria-selected="channelTab === 'email'"
            aria-controls="preview-pane"
            @click="channelTab = 'email'"
          >
            <Mail :size="18" aria-hidden="true" /> Email
          </button>
          <button
            id="tab-sms"
            type="button"
            role="tab"
            :aria-selected="channelTab === 'sms'"
            aria-controls="preview-pane"
            @click="channelTab = 'sms'"
          >
            <MessageSquare :size="18" aria-hidden="true" /> SMS
          </button>
        </div>
        <div class="tools">
          <div v-show="!showEditor && channelTab === 'email'" class="segmented" role="group" aria-label="Preview width">
            <button type="button" :aria-pressed="device === 'desktop'" aria-label="Desktop width" @click="device = 'desktop'">
              <Monitor :size="18" aria-hidden="true" />
            </button>
            <button type="button" :aria-pressed="device === 'mobile'" aria-label="Phone width" @click="device = 'mobile'">
              <Smartphone :size="18" aria-hidden="true" />
            </button>
          </div>
          <button
            v-if="!showEditor && editable && campaign.content"
            type="button"
            class="btn"
            @click="editingCopy = true"
          >
            <Pencil :size="16" aria-hidden="true" /> Edit copy
          </button>
        </div>
      </div>

      <div class="canvas">
        <div v-show="showEditor" class="editor">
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
        </div>
        <div v-show="!showEditor" id="preview-pane" role="tabpanel" :aria-labelledby="`tab-${channelTab}`">
          <PreviewPanel
            :preview="s.preview.data"
            :version="s.preview.version"
            :loading="s.preview.loading"
            :error="s.preview.error"
            :has-copy="campaign.segment !== null && campaign.content !== null"
            :channel="channelTab"
            :device="device"
            @retry="composer.loadPreview()"
          />
        </div>
      </div>
    </div>

    <!-- Bottom: approval, always in reach. -->
    <footer class="action-bar" aria-label="Approval">
      <ErrorNotice
        v-if="s.approve.error && !approved"
        class="approve-error"
        :data-testid="TESTIDS.approveError"
        :error="s.approve.error"
        :title="s.approve.conflict ? 'Not approved: the campaign changed' : 'Not approved'"
        :retry-label="approveRetryLabel"
        @retry="onApproveRetry"
      >
        <div v-if="s.approve.conflict" class="conflict" data-conflict="true">
          <p>
            You approved version {{ s.approve.conflict.reviewed }}, but the campaign is now at version
            {{ s.approve.conflict.current }}. Nothing was sent. The page shows the current version; what changed:
          </p>
          <ul>
            <li v-for="c in s.approve.conflict.changes" :key="c">{{ c }}</li>
          </ul>
          <p>Review it, then approve again.</p>
        </div>
      </ErrorNotice>
      <div class="bar">
        <RouterLink to="/" class="back"><ArrowLeft :size="18" aria-hidden="true" /> <span class="back-label">Campaigns</span></RouterLink>
        <template v-if="approved">
          <span class="muted">This campaign was approved and is {{ campaign.status }}.</span>
          <RouterLink :to="{ name: 'campaign-dashboard', params: { id: campaign.id } }" class="btn btn-primary">
            See delivery
          </RouterLink>
        </template>
        <template v-else>
          <span class="hint muted" role="status">
            <template v-if="approveCounts">
              <strong class="tabular">{{ approveCounts }}</strong>
              <span class="sep" aria-hidden="true">·</span>
            </template>
            {{ approveHint }}
          </span>
          <button
            type="button"
            class="btn btn-primary btn-lg"
            :data-testid="TESTIDS.approveButton"
            :disabled="!canApprove"
            :aria-busy="s.approve.loading"
            @click="approve"
          >
            {{ s.approve.loading ? 'Approving…' : `Approve version ${campaign.version} and send` }}
          </button>
        </template>
      </div>
    </footer>

    <ConfirmDialog
      :open="confirmRewrite"
      title="Write new copy?"
      message="Writing new copy replaces the SMS and email text and discards your unsaved edits."
      confirm-label="Discard edits and write new copy"
      cancel-label="Keep my edits"
      @confirm="rewriteCopy"
      @cancel="confirmRewrite = false"
    />
  </div>
</template>

<style scoped>
.page-state {
  max-width: var(--content-width);
  margin: 0 auto;
  padding: var(--space-7) var(--space-6);
}

/* Two columns under the app header, the approval bar across the bottom. */
.review {
  display: grid;
  grid-template-columns: minmax(400px, 560px) minmax(0, 1fr);
  grid-template-rows: 1fr auto;
  min-height: calc(100vh - var(--header-height) - 1px);
}

.details {
  border-right: 1px solid var(--line);
  padding: var(--space-6) var(--space-6) var(--space-7);
  display: grid;
  align-content: start;
  gap: var(--space-5);
  min-width: 0;
}
.title-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3) var(--space-4);
}
.title-row h1 {
  font-size: var(--text-xl);
}
.block {
  border-top: 1px solid var(--line);
  padding-top: var(--space-5);
  display: grid;
  gap: var(--space-3);
}
.block h2 {
  font-size: var(--text-md);
}
.brief {
  margin: 0;
  white-space: pre-wrap;
  background: var(--surface-sunken);
  border-radius: var(--radius-sm);
  padding: var(--space-3) var(--space-4);
}
/* The audience card is a section of this column, not a card inside it. */
.details :deep(.card) {
  border: 0;
  border-radius: 0;
  padding: 0;
  background: transparent;
}

.messages {
  background: var(--surface-sunken);
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.toolbar {
  position: sticky;
  top: 0;
  z-index: 2;
  min-height: var(--header-height);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-4);
  padding: 0 var(--space-5);
  background: var(--surface);
  border-bottom: 1px solid var(--line);
}
.tabs {
  display: flex;
  align-self: stretch;
  gap: var(--space-5);
}
.tabs button {
  font: inherit;
  font-size: var(--text-md);
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  padding: 0 var(--space-1);
  border: 0;
  border-bottom: 2px solid transparent;
  background: none;
  color: var(--ink-soft);
  cursor: pointer;
}
.tabs button[aria-selected='true'] {
  color: var(--ink);
  font-weight: 600;
  border-bottom-color: var(--ink);
}
.tools {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}
.segmented {
  display: inline-flex;
  gap: var(--space-1);
}
.segmented button {
  width: var(--control-height);
  height: var(--control-height);
  display: inline-grid;
  place-items: center;
  border: 0;
  border-radius: var(--radius-sm);
  background: none;
  color: var(--ink-soft);
  cursor: pointer;
}
.segmented button[aria-pressed='true'] {
  background: var(--surface-sunken);
  color: var(--ink);
}
.canvas {
  flex: 1;
  padding: var(--space-6) var(--space-5) var(--space-7);
}
.editor {
  max-width: 720px;
  margin: 0 auto;
}

.action-bar {
  grid-column: 1 / -1;
  position: sticky;
  bottom: 0;
  z-index: 3;
  background: var(--surface);
  border-top: 1px solid var(--line);
  padding: var(--space-3) var(--space-5);
  display: grid;
  gap: var(--space-3);
}
.bar {
  display: flex;
  align-items: center;
  gap: var(--space-4);
}
.back {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  text-decoration: none;
  margin-right: auto;
}
.back:hover {
  text-decoration: underline;
}
.hint {
  text-align: right;
}
.hint strong {
  color: var(--ink);
  font-weight: 600;
}
.sep {
  margin: 0 var(--space-2);
}
.approve-error {
  max-width: 880px;
  margin-left: auto;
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

/* One column below tablet width: details, then the messages. */
@media (max-width: 960px) {
  .review {
    grid-template-columns: minmax(0, 1fr);
    grid-template-rows: auto auto auto;
  }
  .details {
    border-right: 0;
    border-bottom: 1px solid var(--line);
    padding: var(--space-5) var(--space-4);
  }
  .canvas {
    padding: var(--space-4);
  }
  .toolbar {
    padding: 0 var(--space-4);
  }
  /* The preview is already at phone width here. */
  .segmented {
    display: none;
  }
  .action-bar {
    padding: var(--space-3) var(--space-4);
  }
  .bar {
    flex-wrap: wrap;
  }
  .back-label {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
    white-space: nowrap;
  }
  .hint {
    order: 3;
    flex: 1 1 100%;
    text-align: left;
    font-size: var(--text-sm);
  }
}
</style>
