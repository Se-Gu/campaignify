<script setup lang="ts">
// The composer: brief → audience → streamed copy → approve.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import CopyCards from '../composer/CopyCards.vue'
import SegmentCard from '../composer/SegmentCard.vue'
import { useComposer } from '../composer/store.ts'
import { useSegmentSchema } from '../composer/segmentSchema.ts'
import { TESTIDS } from '../testids.ts'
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

watch(
  () => props.id,
  (id) => {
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
const approved = computed(
  () => campaign.value?.status === 'sending' || campaign.value?.status === 'completed',
)
const canApprove = computed(
  () =>
    campaign.value?.status === 'ready' &&
    !s.segment.loading &&
    !s.content.loading &&
    !s.approve.loading &&
    s.approve.result === null,
)
const approveHint = computed(() => {
  const c = campaign.value
  if (!c?.segment) return 'Approval needs an audience and valid copy.'
  if (!c.content || s.content.loading) return 'Approval needs valid copy.'
  const { sms, email } = c.segment.counts
  const n = new Intl.NumberFormat('en')
  return `Approving queues ${n.format(sms.reachable)} SMS and ${n.format(email.reachable)} emails. Nothing is sent before you approve.`
})

async function approve() {
  // The button is disabled while in flight, and the store ignores a second
  // call; the server's idempotent approval covers what the UI cannot.
  if (!canApprove.value) return
  const result = await composer.approve()
  if (result !== null) {
    await router.push({ name: 'campaign-dashboard', params: { id: result.campaign_id } })
  }
}

// A version conflict means the campaign changed since it was reviewed: show
// the current version instead of approving blind.
function onApproveRetry() {
  if (s.approve.error?.code === 'version_conflict') reload()
  else void approve()
}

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
          @regenerate="composer.runSegment()"
        />

        <CopyCards
          :content="campaign.content"
          :stream="s.content.stream"
          :streaming="s.content.loading"
          :error="s.content.error"
          :copy-stale="campaign.copy_stale"
          :has-segment="campaign.segment !== null"
          :placeholder-lengths="campaign.segment?.placeholder_lengths ?? null"
          :editable="editable"
          @generate="composer.runContent()"
          @cancel="composer.cancelContent()"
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
              title="Not approved"
              :retry-label="s.approve.error.code === 'version_conflict' ? 'Reload the campaign' : 'Try again'"
              @retry="onApproveRetry"
            />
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
</style>
