import { expect, test } from '@playwright/test';

const password = process.env.NODE_E2E_PASSWORD;

test.beforeEach(() => {
  test.skip(!password, 'Set NODE_E2E_PASSWORD for the disposable NODE instance.');
});

test('authenticates, protects data, navigates, and signs out', async ({ page, request }) => {
  const unauthorized = await request.get('/api/v1/metrics');
  expect(unauthorized.status()).toBe(401);
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible();
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password!);
  await page.getByRole('button', { name: 'Sign in' }).click();

  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();
  await page.getByRole('button', { name: '24h' }).click();
  await expect(page.getByRole('button', { name: '24h' })).toHaveAttribute('aria-pressed', 'true');
  await expect(page.getByRole('img', { name: /Historical CPU utilization/ })).toBeVisible();
  const metrics = page.getByRole('group', { name: 'Telemetry metric' });
  await metrics.getByRole('button', { name: 'Network' }).click();
  await expect(page.getByRole('img', { name: /Historical network throughput/ })).toBeVisible();
  await expect(metrics.getByRole('button', { name: 'Network' })).toHaveAttribute('aria-pressed', 'true');
  await expect(page.getByRole('button', { name: '24h' })).toHaveAttribute('aria-pressed', 'true');

  expect(await page.evaluate(async () => {
    await navigator.serviceWorker.ready;
    const names = (await caches.keys()).filter((name) => name.startsWith('node-static-'));
    for (const name of names) {
      const cache = await caches.open(name);
      if ((await cache.keys()).some((request) => new URL(request.url).pathname.startsWith('/api/'))) return false;
    }
    return true;
  })).toBe(true);
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth === innerWidth)).toBe(true);

  const nav = page.getByRole('navigation', { name: 'Main navigation' });
  await nav.getByRole('link', { name: 'Overview' }).focus();
  await page.keyboard.press('ArrowRight');
  await expect(nav.getByRole('link', { name: 'Containers' })).toBeFocused();
  for (const section of ['Containers', 'Storage', 'Actions', 'Terminal', 'Settings']) {
    await nav.getByRole('link', { name: section }).click();
    await expect(page.getByRole('heading', { name: section, exact: true })).toBeVisible();
    await expect(nav.getByRole('link', { name: section })).toHaveAttribute('aria-current', 'page');
  }
  await page.getByRole('main').getByRole('button', { name: 'Sign out', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible();
  expect((await page.request.get('/api/v1/metrics')).status()).toBe(401);
});

test('creates, pins, runs, and audits a registered script', async ({ page }, info) => {
  test.skip(process.env.NODE_E2E_ACTIONS !== '1', 'Requires a disposable local runner with an action fixture.');
  const command = process.env.NODE_E2E_ACTION_COMMAND ?? 'print';
  const commandName = command.replace(/^script:/, '');
  await page.goto('/actions');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password!);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.getByRole('button', { name: 'Add shortcut' }).click();
  const name = 'Print from ' + info.project.name + ' ' + Date.now();
  await page.getByLabel('Name', { exact: true }).fill(name);
  await page.getByLabel('Script or command').selectOption(command);
  await page.getByLabel('Pin to overview').check();
  await page.getByRole('button', { name: 'Save shortcut' }).click();
  const action = page.getByRole('article').filter({ hasText: name });
  await expect(action).toBeVisible();
  await action.getByRole('button', { name: 'Run', exact: true }).click();
  await page.getByRole('button', { name: 'Run action' }).click();
  const execution = page.getByRole('dialog', { name: 'EXECUTION / ' + commandName });
  await expect(execution.getByLabel('Action output')).toContainText('NODE integration fixture');
  await expect(execution.getByText('succeeded · exit 0')).toBeVisible();
  await execution.getByRole('button', { name: 'Close dialog' }).click();
  await page.getByRole('navigation').getByRole('link', { name: 'Overview' }).click();
  await expect(page.getByRole('button', { name })).toBeVisible();
  await page.getByRole('navigation').getByRole('link', { name: 'Settings' }).click();
  await expect(page.getByRole('row').filter({ hasText: 'action.finish' }).first()).toContainText('succeeded');
});

test('opens a verified SSH shell in xterm and manages tabs', async ({ page }, info) => {
  test.skip(process.env.NODE_E2E_TERMINAL !== '1', 'Requires a disposable verified SSH terminal target.');
  await page.goto('/terminal');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password!);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Disconnect' })).toBeVisible();
  await expect(page.locator('.terminal-footer .status-label')).toHaveText('connected');
  await page.locator('.xterm-helper-textarea').focus();
  await page.keyboard.type("printf 'NODE_%s\\n' SHELL_READY");
  await page.keyboard.press('Enter');
  await expect(page.locator('.xterm-rows')).toContainText('NODE_SHELL_READY');
  const captureKey = "stty -icanon -isig -echo; printf 'NODE_%s\\n' WAITING; " +
    "code=$(dd bs=1 count=1 2>/dev/null | od -An -tu1); stty sane; printf 'NODE_KEY_%s\\n' " + '"$((code))"';
  await page.keyboard.type(captureKey);
  await page.keyboard.press('Enter');
  await expect(page.locator('.xterm-rows')).toContainText('NODE_WAITING');
  if (info.project.name === 'android') await page.getByRole('button', { name: 'Ctrl+C', exact: true }).click();
  else await page.keyboard.press('Control+c');
  await expect(page.locator('.xterm-rows')).toContainText('NODE_KEY_3');
  await page.getByRole('button', { name: 'New terminal tab' }).click();
  await expect(page.getByRole('button', { name: 'Session 2', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await page.getByRole('button', { name: 'Session 1', exact: true }).click();
  await page.getByRole('button', { name: 'Disconnect' }).click();
  await expect(page.locator('.terminal-footer .status-label:visible')).toHaveText('closed');
});
