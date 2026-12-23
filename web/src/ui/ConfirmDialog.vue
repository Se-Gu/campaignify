<script setup lang="ts">
// An in-app confirmation for an action that throws work away.
//
// Keyboard and screen readers: it is an alertdialog; focus moves to the safe
// choice ("keep") when it opens, Tab stays inside it, Escape or a click on the
// backdrop keeps the work, and focus returns to where it was when it closes.
// It is not teleported, so it stays inside the card that asked.
import { nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'

const props = withDefaults(
  defineProps<{
    open: boolean
    title: string
    message: string
    /** the destructive action */
    confirmLabel: string
    /** the safe action: keeps the work */
    cancelLabel?: string
  }>(),
  { cancelLabel: 'Keep editing' },
)
const emit = defineEmits<{ confirm: []; cancel: [] }>()

const uid = useId()
const dialog = ref<HTMLElement | null>(null)
const cancelButton = ref<HTMLButtonElement | null>(null)
let opener: HTMLElement | null = null

watch(
  () => props.open,
  async (open) => {
    if (open) {
      opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
      await nextTick()
      cancelButton.value?.focus()
    } else {
      restoreFocus()
    }
  },
  { immediate: true, flush: 'post' },
)

function restoreFocus() {
  // The opener may have been removed meanwhile (the action replaced the view).
  if (opener?.isConnected) opener.focus()
  opener = null
}
onBeforeUnmount(() => {
  if (props.open) restoreFocus()
})

function focusables(): HTMLElement[] {
  return [...(dialog.value?.querySelectorAll<HTMLElement>('button:not(:disabled)') ?? [])]
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    emit('cancel')
    return
  }
  if (e.key !== 'Tab') return
  const items = focusables()
  const first = items[0]
  const last = items.at(-1)
  if (!first || !last) return
  const active = document.activeElement
  if (e.shiftKey && (active === first || !dialog.value?.contains(active))) {
    e.preventDefault()
    last.focus()
  } else if (!e.shiftKey && (active === last || !dialog.value?.contains(active))) {
    e.preventDefault()
    first.focus()
  }
}
</script>

<template>
  <div v-if="open" class="backdrop" data-role="confirm-backdrop" @click.self="emit('cancel')">
    <div
      ref="dialog"
      class="dialog"
      role="alertdialog"
      aria-modal="true"
      :aria-labelledby="`${uid}-title`"
      :aria-describedby="`${uid}-message`"
      data-role="confirm-dialog"
      @keydown="onKeydown"
    >
      <h2 :id="`${uid}-title`">{{ title }}</h2>
      <p :id="`${uid}-message`">{{ message }}</p>
      <div class="row actions">
        <button ref="cancelButton" type="button" class="btn btn-primary" data-action="keep" @click="emit('cancel')">
          {{ cancelLabel }}
        </button>
        <button type="button" class="btn btn-danger" data-action="discard" @click="emit('confirm')">
          {{ confirmLabel }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.backdrop {
  position: fixed;
  inset: 0;
  z-index: 50;
  display: grid;
  place-items: center;
  padding: var(--space-4);
  background: rgba(29, 35, 39, 0.5);
}
.dialog {
  width: min(28rem, 100%);
  max-height: 100%;
  overflow: auto;
  display: grid;
  gap: var(--space-3);
  padding: var(--space-5);
  border-radius: var(--radius);
  background: var(--surface);
  color: var(--ink);
  box-shadow: 0 12px 40px rgba(0, 0, 0, 0.25);
}
.dialog p {
  margin: 0;
}
.actions {
  justify-content: flex-end;
}
</style>
