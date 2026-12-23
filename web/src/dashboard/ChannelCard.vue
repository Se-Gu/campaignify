<script setup lang="ts">
// One channel's live delivery counters.
import { computed } from 'vue'
import { TESTIDS } from '../testids.ts'
import { barSegments, type ChannelSummary } from './progress.ts'

const props = defineProps<{
  summary: ChannelSummary
  /** the campaign is complete: the figures are final and there is no live rate */
  final?: boolean
}>()

const fmt = new Intl.NumberFormat('en')
const rate = new Intl.NumberFormat('en', { maximumFractionDigits: 1 })
const label = computed(() => (props.summary.channel === 'sms' ? 'SMS' : 'Email'))
const percent = computed(() => Math.round(props.summary.fraction * 100))
const segments = computed(() => barSegments(props.summary).filter((seg) => seg.count > 0))
/** A finished campaign sends nothing, so its last rate would read as a live one. */
const throughput = computed(() => (props.final ? '—' : `${rate.format(props.summary.perSecond)} msg/s`))
const progressText = computed(
  () => `${fmt.format(props.summary.finished)} of ${fmt.format(props.summary.total)} finished`,
)
</script>

<template>
  <section
    class="card"
    :data-testid="TESTIDS.dashboardChannel"
    :data-channel="summary.channel"
    :aria-label="`${label} delivery`"
  >
    <div class="card-head">
      <h2>{{ label }}</h2>
      <span class="muted tabular">
        <span v-if="final" class="sr-only">No live rate, the campaign is complete </span>
        <span
          :data-testid="TESTIDS.dashboardThroughput"
          :title="final ? 'The campaign is complete: no live rate' : 'Messages sent per second, over the last 5 seconds'"
          >{{ throughput }}</span
        >
      </span>
    </div>

    <p v-if="summary.total === 0" class="muted empty">
      Nobody in this audience is reachable by {{ label }}, so nothing is sent on this channel.
    </p>

    <template v-else>
      <div
        class="bar"
        role="progressbar"
        :aria-label="`${label} messages finished`"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-valuenow="percent"
        :aria-valuetext="progressText"
      >
        <span
          v-for="seg in segments"
          :key="seg.key"
          class="seg"
          :class="seg.key"
          :data-segment="seg.key"
          :data-count="seg.count"
          :style="{ width: `${seg.percent}%` }"
        />
      </div>
      <p class="muted tabular small" data-role="progress-text">{{ progressText }}</p>

      <dl class="counters">
        <div>
          <dt>Sent</dt>
          <dd class="tabular ok" :data-testid="TESTIDS.dashboardSent">{{ fmt.format(summary.sent) }}</dd>
        </div>
        <div>
          <dt>Retrying</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardRetrying">
            {{ fmt.format(summary.retrying) }}
          </dd>
        </div>
        <div>
          <dt>Failed</dt>
          <dd class="tabular" :class="{ bad: summary.failed > 0 }" :data-testid="TESTIDS.dashboardFailed">
            {{ fmt.format(summary.failed) }}
          </dd>
        </div>
        <div>
          <dt>Skipped</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardDropped">{{ fmt.format(summary.skipped) }}</dd>
        </div>
      </dl>

      <p class="muted small legend">
        Retrying: a try failed and the next one is scheduled. Skipped: dropped before sending, for example because
        consent was withdrawn.
      </p>

      <dl class="counters inflight">
        <div>
          <dt>Queued</dt>
          <dd class="tabular" data-role="queued">{{ fmt.format(summary.queued) }}</dd>
        </div>
        <div>
          <dt>In progress</dt>
          <dd class="tabular" data-role="in-progress">{{ fmt.format(summary.inProgress) }}</dd>
        </div>
      </dl>
      <p v-if="summary.inProgress > 0" class="muted small legend">
        In progress means a worker has picked the message up. Some of these are being sent right now; the others are
        waiting for their turn under the 100 messages per second limit.
      </p>
    </template>
  </section>
</template>

<style scoped>
.bar {
  display: flex;
  height: 8px;
  border-radius: 4px;
  background: var(--accent-soft);
  overflow: hidden;
}
/* No width transition: the bar must always show the current figures. */
.seg {
  display: block;
  height: 100%;
}
.seg.sent {
  background: var(--ok);
}
.seg.skipped {
  background: var(--ink-soft);
}
.seg.failed {
  background: var(--danger);
}
.seg.retrying {
  background: var(--warn);
}
.empty {
  margin: 0;
}
.small {
  margin: 0;
  font-size: 0.85rem;
}
.counters {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: var(--space-3);
}
@media (max-width: 520px) {
  .counters {
    grid-template-columns: repeat(2, 1fr);
  }
}
.counters dt {
  font-size: 0.85rem;
  color: var(--ink-soft);
}
.counters dd {
  margin: 0;
  font-size: 1.4rem;
  font-weight: 700;
}
.inflight {
  grid-template-columns: repeat(2, 1fr);
}
.inflight dd {
  font-size: 1.1rem;
  font-weight: 600;
}
.ok {
  color: var(--ok);
}
.bad {
  color: var(--danger);
}
</style>
