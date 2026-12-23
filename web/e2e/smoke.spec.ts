import { expect, test } from '@playwright/test'

// Wave 0 smoke: the SPA loads through nginx and client-side routing works.
test('app shell loads and navigates to a new campaign', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByRole('link', { name: 'Campaign Composer' })).toBeVisible()
  await expect(page.getByRole('heading', { level: 1, name: 'Campaigns' })).toBeVisible()

  await page.getByRole('link', { name: 'New campaign' }).click()
  await expect(page).toHaveURL(/\/campaigns\/new$/)
  await expect(page.getByRole('heading', { level: 1, name: 'New campaign' })).toBeVisible()

  // A deep link must hit the SPA fallback, not a 404 from nginx.
  const res = await page.goto('/campaigns/new')
  expect(res?.status()).toBe(200)
  await expect(page.getByRole('heading', { level: 1, name: 'New campaign' })).toBeVisible()
})
