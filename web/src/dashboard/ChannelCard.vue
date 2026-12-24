<script setup lang="ts">
// One channel's live delivery figures: a column of the sending page.
import { Mail, MessageSquare } from '@lucide/vue'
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
const icon = computed(() => (props.summary.channel === 'sms' ? MessageSquare : Mail))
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
    class="channel"
    :data-testid="TESTIDS.dashboardChannel"
    :data-channel="summary.channel"
    :aria-label="`${label} delivery`"
  >
    <header class="head">
      <h2><component :is="icon" :size="18" :stroke-width="1.75" aria-hidden="true" />{{ label }}</h2>
      <span class="muted tabular rate">
        <span v-if="final" class="sr-only">No live rate, the campaign is complete </span>
        <span
          :data-testid="TESTIDS.dashboardThroughput"
          :title="final ? 'The campaign is complete: no live rate' : 'Messages sent per second, over the last 5 seconds'"
          >{{ throughput }}</span
        >
      </span>
    </header>

    <p v-if="summary.total === 0" class="muted empty">
      Nobody in this audience is reachable by {{ label }}, so nothing is sent on this channel.
    </p>

    <template v-else>
      <p class="figure tabular">
        <span class="big">{{ percent }}%</span>
        <span class="muted" data-role="progress-text">{{ progressText }}</span>
      </p>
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

      <dl class="counters">
        <div>
          <dt><span class="key sent" aria-hidden="true" />Sent</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardSent">{{ fmt.format(summary.sent) }}</dd>
        </div>
        <div>
          <dt><span class="key retrying" aria-hidden="true" />Retrying</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardRetrying">{{ fmt.format(summary.retrying) }}</dd>
        </div>
        <div>
          <dt><span class="key failed" aria-hidden="true" />Failed</dt>
          <dd class="tabular" :class="{ bad: summary.failed > 0 }" :data-testid="TESTIDS.dashboardFailed">
            {{ fmt.format(summary.failed) }}
          </dd>
        </div>
        <div>
          <dt><span class="key skipped" aria-hidden="true" />Skipped</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardDropped">{{ fmt.format(summary.skipped) }}</dd>
        </div>
      </dl>

      <dl class="inflight">
        <div>
          <dt>Queued</dt>
          <dd class="tabular" data-role="queued">{{ fmt.format(summary.queued) }}</dd>
        </div>
        <div>
          <dt>In progress</dt>
          <dd class="tabular" data-role="in-progress">{{ fmt.format(summary.inProgress) }}</dd>
        </div>
      </dl>
      <p v-if="summary.inProgress > 0" class="muted small">
        In progress means a worker has picked the message up. Some of these are being sent right now; the others are
        waiting for their turn under the 100 messages per second limit.
      </p>
    </template>
  </section>
</template>

<style scoped>
.channel {
  display: grid;
  gap: var(--space-4);
  align-content: start;
  padding: var(--space-5);
}
.head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: var(--space-3);
}
h2 {
  margin: 0;
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--text-md);
  font-weight: 600;
}
.rate {
  font-size: var(--text-sm);
}
p {
  margin: 0;
}
.figure {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-3);
}
.big {
  font-size: var(--text-xl);
  font-weight: 600;
  letter-spacing: -0.02em;
}
.bar {
  display: flex;
  height: var(--space-2);
  border-radius: var(--radius-sm);
  background: var(--surface-sunken);
  box-shadow: inset 0 0 0 1px var(--line);
  overflow: hidden;
}
/* No width transition: the bar must always show the current figures. */
.seg {
  display: block;
  height: 100%;
}
.sent {
  background: var(--ok);
}
.skipped {
  background: var(--idle);
}
.failed {
  background: var(--danger);
}
.retrying {
  background: var(--pending);
}
.counters,
.inflight {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  border-top: 1px solid var(--line);
}
.counters > div,
.inflight > div {
  padding-top: var(--space-3);
}
dt {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--text-sm);
  color: var(--ink-soft);
}
.key {
  width: var(--space-2);
  height: var(--space-2);
  border-radius: 50%;
}
.counters dd {
  margin: var(--space-1) 0 0;
  font-size: var(--text-lg);
  font-weight: 600;
}
.inflight {
  grid-template-columns: repeat(2, 1fr);
  border-top: 0;
}
.inflight > div {
  display: flex;
  justify-content: space-between;
  gap: var(--space-3);
  padding-right: var(--space-5);
  font-size: var(--text-sm);
}
.inflight dd {
  margin: 0;
  font-weight: 600;
}
.bad {
  color: var(--danger);
}
.small,
.empty {
  font-size: var(--text-sm);
}
@media (max-width: 520px) {
  .channel {
    padding: var(--space-4);
  }
  .counters {
    grid-template-columns: repeat(2, 1fr);
  }
}
</style>
