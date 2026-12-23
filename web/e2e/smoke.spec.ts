import { expect, test } from '@playwright/test'

// Smoke: the SPA loads through nginx and client-side routing works.
test('app shell loads; the home page holds the brief box and the list', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByRole('link', { name: 'Campaignify' })).toBeVisible()
  await expect(page.getByRole('heading', { level: 1, name: 'New campaign' })).toBeVisible()
  await expect(page.getByRole('heading', { level: 2, name: 'Campaigns' })).toBeVisible()
  await expect(page.getByRole('textbox', { name: /Campaign brief/ })).toBeVisible()

  // A deep link must hit the SPA fallback, not a 404 from nginx; the old
  // new-campaign address lands on the brief box.
  const res = await page.goto('/campaigns/new')
  expect(res?.status()).toBe(200)
  await expect(page).toHaveURL(/\/$/)
  await expect(page.getByRole('textbox', { name: /Campaign brief/ })).toBeVisible()
})
