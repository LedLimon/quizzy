import { expect, test } from '@playwright/test';
import { readFileSync, readdirSync } from 'node:fs';
import expired from '../../contracts/examples/expired.json' with { type: 'json' };
import { csrfToken, games, initData, me, mockTelegram } from './telegram';

test('uses raw Telegram data, scopes only All games and follows server permissions', async ({ page }) => {
  await page.clock.setFixedTime(new Date('2026-12-21T14:00:00Z'));
  await mockTelegram(page);
  const login = page.waitForRequest('**/auth/telegram');
  const profile = page.waitForRequest('**/api/v1/me');
  await page.goto('/?tgWebAppStartParam=other&isAdmin=true');
  expect((await login).method()).toBe('POST');
  expect((await login).postDataJSON()).toEqual({ initData });
  expect((await login).headers()['idempotency-key']).toMatch(/^[a-f0-9-]{36}$/);
  expect((await login).headers()['x-csrf-token']).toBeUndefined();
  expect(await (await profile).headerValue('cookie')).toContain('quizzy_session=example');
  await expect(page.getByRole('article')).toHaveCount(2);
  for (const { teamName } of games.items) {
    await expect(page.getByRole('article').filter({ hasText: teamName })).toHaveCount(1);
  }

  const team = page.getByRole('combobox', { name: 'Команда' });
  await page.getByRole('button', { name: 'Все игры' }).tap();
  await expect(team).toHaveValue(me.teams[0].teamId);
  await expect(page.getByRole('button', { name: 'Настройки' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Управлять', exact: true })).toBeVisible();
  await expect(page.getByRole('article')).toHaveCount(1);

  await team.selectOption(me.teams[1].teamId);
  await expect(page.getByText('Игрок', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Настройки' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Выйти', exact: true })).toBeVisible();
  await expect(page.getByRole('article')).toContainText('Мосты');
  await expect(page.getByText(/управление/i)).toHaveCount(0);

  const assigned = structuredClone(games.items[1]);
  assigned.actions.canManage = true;
  assigned.captain = { memberId: me.teams[1].memberId, displayName: me.teams[1].displayName };
  await page.route('**/teams/*/tasks', route => route.fulfill({ json: { items: [] } }));
  await page.route('**/api/v1/games?*', route => route.fulfill({ json: { items: [assigned], nextCursor: null } }));
  await page.getByRole('button', { name: 'Мои игры' }).tap();
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.getByRole('button', { name: 'Все игры' }).tap();
  await expect(team).toHaveValue(assigned.teamId);
  await expect(page.getByRole('button', { name: 'Управлять', exact: true })).toBeVisible();
});

test('a foreign link grants no membership or filter, even with a bad suggestion', async ({ page }) => {
  await mockTelegram(page, 'start_param=foreign');
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [me.teams[1]] } }));
  await page.goto('/?startapp=' + me.teams[0].teamId);
  await expect(page.getByRole('article')).toHaveCount(1);
  const request = page.waitForRequest(/\/api\/v1\/games/);
  await page.getByRole('button', { name: 'Все игры' }).tap();
  expect(new URL((await request).url()).search).toBe('');
  await expect(page.getByRole('combobox')).toHaveValue('');
  await expect(page.getByRole('article')).toContainText('Мосты');
  await expect(page.getByText('Север')).toHaveCount(0);
});

test('distinguishes a failed membership check from a profile without teams', async ({ page }) => {
  await mockTelegram(page);
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [], suggestedTeamId: null } }));
  await page.route('**/api/v1/me', route => route.fulfill({
    status: 503, json: { ...expired, code: 'MEMBERSHIP_UNAVAILABLE' },
  }), { times: 1 });
  await page.goto('/');
  await expect(page.getByRole('alert')).toContainText('проверить членство');
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByText('Как подключиться')).toBeVisible();
  await expect(page.getByText(/Откройте сообщение с играми в чате команды/)).toBeVisible();
  await expect(page.getByRole('navigation')).toHaveCount(0);
});

test('a rejected link hides the previous schedule without exposing server details', async ({ page }) => {
  await mockTelegram(page, 'start_param=foreign');
  await page.route('**/api/v1/games?*', route => route.fulfill({
    status: 404, json: { ...expired, code: 'NOT_FOUND', message: 'internal-example' },
  }));
  await page.goto('/');
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.getByRole('button', { name: 'Все игры' }).tap();
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  await expect(page.getByRole('article')).toHaveCount(0);
  await expect(page.getByText(/Север|Мосты|internal-example/)).toHaveCount(0);
});

test('requires login if another Telegram account replaced the cookie in the background', async ({ page }) => {
  await mockTelegram(page);
  await page.goto('/');
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, userId: me.teams[1].memberId } }));
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await expect(page.getByRole('alert')).toContainText('Сессия истекла');
  await expect(page.getByRole('article')).toHaveCount(0);
});

test('expires on a protected request, signs in again and logs out with CSRF', async ({ page }) => {
  await mockTelegram(page);
  await page.route('**/api/v1/games?*', route => route.fulfill({ status: 401, json: expired }));
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры' }).tap();
  await expect(page.getByRole('alert')).toContainText('Сессия истекла');
  await expect(page.getByRole('navigation')).toHaveCount(0);
  await page.evaluate(() => { window.Telegram!.WebApp!.initData = 'fresh-example'; });
  const login = page.waitForRequest('**/auth/telegram');
  await page.getByRole('button', { name: 'Войти снова' }).tap();
  expect((await login).postDataJSON()).toEqual({ initData: 'fresh-example' });
  await expect(page.getByRole('article')).toHaveCount(2);
  const logout = page.waitForRequest('**/auth/logout');
  await page.getByRole('button', { name: 'Выйти' }).tap();
  expect((await logout).method()).toBe('POST');
  expect((await logout).headers()['x-csrf-token']).toBe(csrfToken);
  expect((await logout).headers()['idempotency-key']).not.toBe((await login).headers()['idempotency-key']);
  await expect(page.getByText('Вы вышли из Quizzy')).toBeVisible();
  await expect(page.getByRole('article')).toHaveCount(0);
});

test('refreshes both membership and schedule every 15s, pauses in background and checks on return', async ({ page }) => {
  await page.clock.install();
  await page.clock.pauseAt(new Date(Date.now() + 5000));
  await mockTelegram(page);
  let profiles = 0;
  let schedules = 0;
  page.on('request', request => {
    if (request.url().endsWith('/api/v1/me')) profiles++;
    if (request.url().endsWith('/api/v1/me/games')) schedules++;
  });
  await page.goto('/');
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.clock.runFor(14999);
  expect([profiles, schedules]).toEqual([1, 1]);
  await page.clock.runFor(1);
  await expect.poll(() => [profiles, schedules]).toEqual([2, 2]);
  const visibility = (hidden: boolean) => page.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
    document.dispatchEvent(new Event('visibilitychange'));
  }, hidden);
  await visibility(true);
  await page.clock.runFor(45000);
  expect([profiles, schedules]).toEqual([2, 2]);
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [me.teams[1]] } }));
  await visibility(false);
  await expect(page.getByRole('article')).toHaveCount(1);
  await expect.poll(() => [profiles, schedules]).toEqual([3, 3]);
  await expect(page.getByText('Север')).toHaveCount(0);
});

test('a browser query cannot trigger a demo or a login without the Telegram SDK', async ({ page }) => {
  const requests: string[] = [];
  page.on('request', r => { if (r.url().includes('/api/')) requests.push(r.url()); });
  await page.goto('/?demo=empty&initData=fake');
  await expect(page.getByText(/Откройте Quizzy в Telegram/)).toBeVisible();
  expect(requests).toEqual([]);
  const assets = readdirSync('dist/assets').filter(file => file.endsWith('.js'));
  expect(assets.length).toBeGreaterThan(0);
  for (const file of assets) {
    const source = readFileSync('dist/assets/' + file, 'utf8');
    for (const example of [initData, csrfToken, me.userId, games.items[0].gameId, 'Визуальный свояк', 'demoGames']) {
      expect(source.includes(example), example).toBe(false);
    }
  }
});

test('rejects invalid initData and never reads a previous profile', async ({ page }) => {
  await mockTelegram(page, 'invalid-example');
  const requests: string[] = [];
  page.on('request', r => { if (r.url().includes('/api/')) requests.push(r.url()); });
  await page.route('**/auth/telegram', route => route.fulfill({
    status: 401, json: { ...expired, code: 'INVALID_INIT_DATA' },
  }));
  await page.goto('/');
  await expect(page.getByRole('alert')).toContainText('Откройте Quizzy заново в Telegram');
  expect(requests).toHaveLength(1);
  await expect(page.getByRole('navigation')).toHaveCount(0);
});

test('retries login after timeout and checks the cookie before retrying logout', async ({ page }) => {
  await mockTelegram(page);
  const keys: string[] = [];
  const paths: string[] = [];
  page.on('request', request => {
    if (request.method() === 'POST') keys.push(request.headers()['idempotency-key']);
    if (request.url().includes('/api/')) paths.push(new URL(request.url()).pathname);
  });
  await page.route('**/auth/telegram', () => {}, { times: 1 });
  await page.goto('/');
  await expect(page.getByRole('alert')).toHaveText('Не удалось войти через Telegram', { timeout: 15000 });
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.route('**/auth/logout', route => route.abort('timedout'), { times: 1 });
  await page.getByRole('button', { name: 'Выйти' }).tap();
  await expect(page.getByRole('alert')).toHaveText('Не удалось подтвердить выход');
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByText('Вы вышли из Quizzy')).toBeVisible();
  expect(paths.slice(-3)).toEqual(['/api/v1/auth/logout', '/api/v1/me', '/api/v1/auth/logout']);
  expect(keys).toEqual([keys[0], keys[0], keys[2], keys[2]]);
  expect(keys[0]).not.toBe(keys[2]);
});

test('removes the schedule at expiresAt even when polling has stopped', async ({ page }) => {
  await page.clock.install();
  await mockTelegram(page);
  await page.goto('/');
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.clock.fastForward(3601000);
  await expect(page.getByRole('alert')).toContainText('Сессия истекла');
  await expect(page.getByRole('article')).toHaveCount(0);
});
