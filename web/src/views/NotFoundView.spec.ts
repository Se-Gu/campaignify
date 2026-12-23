import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import App from '../App.vue'
import { createAppRouter } from '../router.ts'

enableAutoUnmount(afterEach)

describe('NotFoundView', () => {
  it('renders for an unknown route and links back to the list', async () => {
    const router = createAppRouter(createMemoryHistory())
    await router.push('/no/such/page')
    const w = mount(App, { global: { plugins: [router] } })
    await flushPromises()

    expect(w.get('h1').text()).toBe('Page not found')
    const back = w.get('[data-role="not-found"] a')
    expect(back.text()).toBe('Back to campaigns')
    expect(back.attributes('href')).toBe('/')
  })
})
