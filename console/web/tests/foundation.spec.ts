import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

const realEngine = process.env.CONSOLE_TEST_REAL_ENGINE === '1'
async function login(page: Page) {
  await page.getByLabel('Password').fill('fixture-only-password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(
    page.getByRole('heading', { name: 'Overview', exact: true }),
  ).toBeVisible()
}

test('operator session, read-only workflows, uncertainty, logout', async ({
  page,
}) => {
  await page.goto('/overview')
  await expect(
    page.getByRole('heading', { name: 'Operator sign in' }),
  ).toBeVisible()
  await page.getByLabel('Password').fill('incorrect-password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText(
    'Invalid operator credentials',
  )
  await login(page)
  await expect(
    page.getByRole('heading', { name: 'API liveness' }),
  ).toBeVisible()
  await expect(page.locator('.observation').first()).toContainText('Available')
  await expect(page.locator('.observation').last()).toContainText(
    realEngine ? 'Available' : 'Unavailable',
  )
  await expect(
    page.getByRole('link', { name: 'Deploy', exact: true }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'Operations', exact: true }).click()
  await expect(
    page.getByRole('table').getByText('Outcome uncertain', { exact: true }),
  ).toBeVisible()
  if (!realEngine) {
    await page.getByRole('button', { name: 'Load more' }).click()
  }
  await expect(
    page.getByRole('link', { name: 'Build', exact: true }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'Deploy', exact: true }).click()
  await expect(
    page.getByText('The outcome is uncertain.', { exact: false }),
  ).toBeVisible()
  await expect(page.getByText('FIXTURE-private-summary')).toHaveCount(0)
  await expect(
    page.getByRole('button', { name: 'Retry', exact: true }),
  ).toHaveCount(0)
  await page.getByRole('link', { name: 'Artifacts', exact: true }).click()
  await expect(
    page.getByText('sha256:' + 'b'.repeat(64), { exact: true }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'View build' }).click()
  await expect(page.getByText('Succeeded', { exact: true })).toBeVisible()
  await page.getByRole('link', { name: 'Deployments', exact: true }).click()
  await expect(
    page.getByText('This is not live workload or route status.', {
      exact: false,
    }),
  ).toBeVisible()
  await expect(
    page.getByRole('button', { name: 'Deploy', exact: true }),
  ).toHaveCount(0)
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await expect(
    page.getByRole('heading', { name: 'Operator sign in' }),
  ).toBeVisible()
  const response = await page.request.get('/console/api/v1/repositories')
  expect(response.status()).toBe(401)
})

test('mobile navigation and scope', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/login')
  await expect(
    page.getByRole('heading', { name: 'Operator sign in' }),
  ).toBeVisible()
  await login(page)
  await page.getByRole('button', { name: 'Menu', exact: true }).click()
  await page.getByRole('link', { name: 'Repositories', exact: true }).click()
  await expect(
    page.getByRole('heading', { name: 'Repositories', exact: true }),
  ).toBeVisible()
  await expect(
    page.getByText('20000000-0000-4000-8000-000000000001', { exact: true }),
  ).toBeVisible()
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
})
