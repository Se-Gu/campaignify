import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import { defineComponent, h, nextTick, ref } from 'vue'
import ConfirmDialog from './ConfirmDialog.vue'

enableAutoUnmount(afterEach)

const props = {
  open: true,
  title: 'Discard your changes?',
  message: 'They will be lost.',
  confirmLabel: 'Discard changes',
  cancelLabel: 'Keep editing',
}

const dialogEl = () => document.querySelector<HTMLElement>('[data-role="confirm-dialog"]')
const keep = () => document.querySelector<HTMLButtonElement>('[data-action="keep"]')!
const discard = () => document.querySelector<HTMLButtonElement>('[data-action="discard"]')!

describe('ConfirmDialog', () => {
  it('renders nothing while closed', () => {
    const w = mount(ConfirmDialog, { props: { ...props, open: false } })
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
  })

  it('is a labelled, described, modal alertdialog', () => {
    mount(ConfirmDialog, { props, attachTo: document.body })
    const d = dialogEl()!
    expect(d.getAttribute('role')).toBe('alertdialog')
    expect(d.getAttribute('aria-modal')).toBe('true')
    expect(document.getElementById(d.getAttribute('aria-labelledby')!)?.textContent).toBe('Discard your changes?')
    expect(document.getElementById(d.getAttribute('aria-describedby')!)?.textContent).toBe('They will be lost.')
  })

  it('puts focus on the safe choice when it opens', async () => {
    mount(ConfirmDialog, { props, attachTo: document.body })
    await nextTick()
    expect(document.activeElement).toBe(keep())
  })

  it('Escape cancels and never confirms', async () => {
    const w = mount(ConfirmDialog, { props, attachTo: document.body })
    await nextTick()
    keep().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(w.emitted('cancel')).toHaveLength(1)
    expect(w.emitted('confirm')).toBeUndefined()
  })

  it('a click on the backdrop cancels; a click inside does not', async () => {
    const w = mount(ConfirmDialog, { props, attachTo: document.body })
    await w.get('[data-role="confirm-dialog"]').trigger('click')
    expect(w.emitted('cancel')).toBeUndefined()
    await w.get('[data-role="confirm-backdrop"]').trigger('click')
    expect(w.emitted('cancel')).toHaveLength(1)
  })

  it('the buttons emit their own event', async () => {
    const w = mount(ConfirmDialog, { props, attachTo: document.body })
    await w.get('[data-action="discard"]').trigger('click')
    expect(w.emitted('confirm')).toHaveLength(1)
    await w.get('[data-action="keep"]').trigger('click')
    expect(w.emitted('cancel')).toHaveLength(1)
  })

  it('Tab wraps inside the dialog in both directions', async () => {
    mount(ConfirmDialog, { props, attachTo: document.body })
    await nextTick()
    const tab = (shiftKey: boolean) => {
      const e = new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true, cancelable: true })
      document.activeElement!.dispatchEvent(e)
      return e
    }
    discard().focus()
    expect(tab(false).defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(keep())
    expect(tab(true).defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(discard())
  })

  it('returns focus to the opener when it closes', async () => {
    const Host = defineComponent({
      setup() {
        const open = ref(false)
        return () =>
          h('div', [
            h('button', { id: 'opener', onClick: () => (open.value = true) }, 'Open'),
            h(ConfirmDialog, { ...props, open: open.value, onCancel: () => (open.value = false) }),
          ])
      },
    })
    const w = mount(Host, { attachTo: document.body })
    const opener = document.getElementById('opener')!
    opener.focus()
    await opener.click()
    await nextTick()
    await nextTick()
    expect(document.activeElement).toBe(keep())
    keep().click()
    await nextTick()
    await nextTick()
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
    expect(document.activeElement).toBe(opener)
  })
})
