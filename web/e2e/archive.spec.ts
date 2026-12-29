import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import archive from '../../contracts/examples/archive.json' with { type: 'json' };
import myArchive from '../../contracts/examples/my-archive.json' with { type: 'json' };
import archivedGame from '../../contracts/examples/archived-game.json' with { type: 'json' };
import cancelledGame from '../../contracts/examples/cancelled-game.json' with { type: 'json' };
import noResult from '../../contracts/examples/no-result.json' with { type: 'json' };
import { me, mockTelegram } from './telegram';

const northId = archive.items[0].teamId;
const bridgesId = archive.items[1].teamId;
const northPath = `/api/v1/teams/${northId}/games/${archive.items[0].gameId}`;
const cancelledPath = `/api/v1/teams/${bridgesId}/games/${archive.items[1].gameId}`;
const archiveView = (page: Page) => page.getByRole('button', { name: 'Архив', exact: true });
const all = (page: Page) => page.getByRole('navigation').getByRole('button', { name: 'Все игры' });

async function serveArchive(page: Page) {
  await mockTelegram(page);
  const personal = structuredClone(myArchive) as Schema['PersonalPage'];
  const teams = structuredClone(archive) as Schema['GamesPage'];
  const north = structuredClone(archivedGame) as Schema['GameDetail'];
  const cancelled = structuredClone(cancelledGame) as Schema['GameDetail'];
  const skipped = { ...structuredClone(noResult.game), gameId: '00000000-0000-4000-8000-000000000057',
    myRegistration: null, canEditResult: false } as Schema['Game'];
  skipped.conditions.title = 'Игра без моей записи';
  skipped.conditions.startsAt = '2026-11-30T16:30:00Z';
  north.game.conditions.title = 'Зимний квиз';
  cancelled.game.conditions.title = 'Декабрьская отмена';
  personal.items[0].game.conditions.title = north.game.conditions.title;
  personal.items[1].game.conditions.title = cancelled.game.conditions.title;
  teams.items[0].conditions.title = north.game.conditions.title;
  teams.items[1].conditions.title = cancelled.game.conditions.title;
  teams.items.push(skipped);
  const pages: URL[] = [];

  await page.route(/\/api\/v1\/(?:me\/)?games\?.*\bview=archive\b/, route => {
    const url = new URL(route.request().url());
    pages.push(url);
    const teamId = url.searchParams.get('teamId');
    if (url.pathname.endsWith('/me/games')) {
      return route.fulfill({ json: { ...personal, items: personal.items.filter(({ game }) => !teamId || game.teamId === teamId) } });
    }
    return route.fulfill({ json: { ...teams, items: teams.items.filter(game => !teamId || game.teamId === teamId) } });
  });
  await page.route('**' + northPath, route => route.fulfill({ json: north }));
  await page.route('**' + cancelledPath, route => route.fulfill({ json: cancelled }));
  return { personal, teams, north, cancelled, skipped, pages };
}

test('shows the last personal entry once and separates original lineup, reserve and attendance', async ({ page }) => {
  const { personal, north } = await serveArchive(page);
  const entry = personal.items[0];
  const rejoined = entry.game.myRegistration!;
  expect(rejoined.status).toBe('MAIN');
  const result = north.game.result!;
  result.score = 0;
  result.attendedRegistrationIds = result.attendedRegistrationIds.filter(id => id !== rejoined.registrationId);
  entry.game.result = result;
  const longName = 'ОченьДлинноеИмяУчастникаАрхивнойИгры'.repeat(4);
  north.snapshot!.lineup.main[0].displayName = longName;

  const waiting = structuredClone(entry);
  waiting.game.gameId = '00000000-0000-4000-8000-000000000056';
  waiting.game.conditions.title = 'Старая игра';
  waiting.game.conditions.startsAt = '2024-12-31T21:15:00Z';
  waiting.game.myRegistration = { status: 'WAITLIST', position: 2, registrationId: '00000000-0000-4000-8000-000000000155' };
  const priorEntry = structuredClone(entry);
  priorEntry.game.myRegistration = { status: 'LEFT', position: null, registrationId: '00000000-0000-4000-8000-000000000154' };
  await page.route('**/api/v1/me/games?view=archive', route => route.fulfill({ json: { ...personal, nextCursor: 'older-page' } }));
  await page.route('**/api/v1/me/games?view=archive&cursor=older-page', route => route.fulfill({
    json: { items: [priorEntry, waiting], nextCursor: null },
  }));

  await page.goto('/');
  await archiveView(page).tap();
  await expect(page.getByRole('heading', { name: 'декабрь 2026' })).toBeVisible();
  await expect(page.getByRole('article', { name: 'Зимний квиз' })).toContainText('В составе');
  await expect(page.getByRole('article', { name: 'Зимний квиз' })).toContainText('Не пришёл');
  await expect(page.getByRole('article', { name: 'Декабрьская отмена' })).toContainText('Выписался');
  await expect(page.getByText('Игра без моей записи')).toHaveCount(0);
  await expect(page.getByText('Старая игра')).toHaveCount(0);
  await page.getByRole('button', { name: 'Показать ещё' }).tap();
  await expect(page.getByRole('heading', { name: 'январь 2025' })).toBeVisible();
  await expect(page.getByRole('article', { name: 'Зимний квиз' })).toHaveCount(1);
  await expect(page.getByRole('article', { name: 'Зимний квиз' })).toContainText('В составе');
  await expect(page.getByRole('article', { name: 'Старая игра' })).toContainText('В резерве · №2');

  const gameEntry = page.getByRole('article', { name: 'Зимний квиз' }).getByRole('button', { name: 'Зимний квиз' });
  await gameEntry.tap();
  const outcome = page.getByRole('region', { name: 'Итоги игры' });
  const original = page.getByRole('region', { name: 'Запись на момент старта' });
  await expect(outcome).toContainText('3-е место из 25');
  await expect(outcome).toContainText('Баллы · 0');
  await expect(outcome).toContainText('Не пришёл');
  await expect(outcome).toContainText('Лена');
  await expect(outcome).toContainText('Саша · легионер');
  await expect(outcome).not.toContainText(longName);
  await expect(original).toContainText(longName);
  await expect(original).toContainText('Саша · легионер');
  expect((await page.getByText('Исходный текст о цене').boundingBox())!.height).toBeGreaterThanOrEqual(44);
  await expect(original.locator('ol li')).toHaveText(['Лена', 'Лиза']);
  await expect(page.getByText('2 100 ₽ за команду · Минимальный заказ 500 ₽ с человека')).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
  await page.getByRole('button', { name: 'К архиву' }).tap();
  await expect(gameEntry).toBeFocused();
  await expect(page.getByRole('article', { name: 'Старая игра' })).toBeVisible();
});

test('filters teams and keeps the cancellation and lineup without exposing a left registration', async ({ page }) => {
  const { cancelled, teams, pages } = await serveArchive(page);
  // The list normally excludes LEFT. Ensure it stays private even if list or detail returns it.
  const left = myArchive.items[1].game.myRegistration as Schema['Registration'];
  teams.items[1].myRegistration = left;
  cancelled.game.myRegistration = left;
  cancelled.snapshot!.lineup.waitlist = [{
    registrationId: '00000000-0000-4000-8000-000000000058', memberId: null, displayName: 'Кира',
  }];
  cancelled.game.roster.waitingCount = 1;

  await page.goto('/');
  await archiveView(page).tap();
  await expect(page.getByText('Выписался', { exact: false })).toBeVisible();
  await all(page).tap();
  await expect(archiveView(page)).toHaveAttribute('aria-pressed', 'true');
  const select = page.getByRole('combobox', { name: 'Команда' });
  await select.selectOption('');
  await expect(page.getByText('Игра без моей записи')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'ноябрь 2026' })).toBeVisible();
  await expect(page.getByText('Выписался', { exact: false })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Есть места|Я не записан|Выписаться|Записаться|Встать в резерв/ })).toHaveCount(0);

  await select.selectOption(bridgesId);
  await expect(page.getByRole('article')).toHaveCount(1);
  await page.getByRole('button', { name: 'Декабрьская отмена' }).tap();
  await expect(page.getByText('Игра отменена')).toBeVisible();
  await expect(page.getByText('Площадка закрыта')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Запись на момент отмены' }).locator('ol li')).toHaveText('Кира · легионер');
  await expect(page.getByRole('button', { name: /Внести итоги|Изменить итоги/ })).toHaveCount(0);
  await expect(page.getByText('Выписался', { exact: false })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Выписаться|Записаться|Встать в резерв|Управлять игрой/ })).toHaveCount(0);
  expect(pages.some(url => url.searchParams.get('teamId') === bridgesId)).toBe(true);
  expect(pages.every(url => !url.searchParams.has('available') && !url.searchParams.has('notJoined'))).toBe(true);
});

test('clears open details and the selected team after leaving a group', async ({ page }) => {
  await page.clock.install();
  const { north, teams } = await serveArchive(page);
  const profile = structuredClone(me);
  await page.route('**/api/v1/me', route => route.fulfill({ json: profile }));
  await page.goto('/');
  await all(page).tap();
  await archiveView(page).tap();
  const select = page.getByRole('combobox', { name: 'Команда' });
  await expect(select).toHaveValue(northId);
  await page.getByRole('button', { name: north.game.conditions.title }).tap();
  await expect(page.getByRole('region', { name: 'Запись на момент старта' })).toBeVisible();

  profile.teams = profile.teams.filter(team => team.teamId !== northId);
  // Even an outdated list response must not bring back the former team's cards.
  await page.clock.runFor(16000);
  await expect(select).toHaveValue('');
  await expect(archiveView(page)).toHaveAttribute('aria-pressed', 'true');
  await expect(page.getByRole('article')).toHaveCount(1);
  await expect(page.getByRole('article')).toContainText(teams.items[1].conditions.title);
  await expect(page.getByText(north.game.conditions.title)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'К архиву' })).toHaveCount(0);
  await expect(select.getByRole('option', { name: 'Север' })).toHaveCount(0);
});

test('uses fresh permissions for the result entry and offers a way back from an empty archive', async ({ page }) => {
  const { north, personal } = await serveArchive(page);
  north.game.canEditResult = false;
  north.game.result = null;
  await page.goto('/');
  await archiveView(page).tap();
  await page.getByRole('button', { name: 'Изменить итоги' }).tap();
  await expect(page.getByRole('region', { name: 'Итоги игры' })).toContainText('Явка пока не подтверждена');
  await expect(page.getByRole('button', { name: /Внести итоги|Изменить итоги/ })).toHaveCount(0);
  await page.getByRole('button', { name: 'К архиву' }).tap();
  await expect(page.getByRole('button', { name: 'Зимний квиз' })).toBeFocused();

  personal.items = [];
  await page.getByRole('combobox', { name: 'Команда' }).selectOption(northId);
  await expect(page.getByText('В архиве пока нет игр')).toBeVisible();
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  const schedule = page.getByRole('button', { name: 'Расписание', exact: true });
  await expect(schedule).toHaveAttribute('aria-pressed', 'true');
  await expect(schedule).toBeFocused();
  await all(page).tap();
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await expect(page.getByRole('button', { name: 'Есть места' })).toBeVisible();
});

test('retries an archive page in place and clears the archive when direct access is refused', async ({ page }) => {
  const { personal } = await serveArchive(page);
  personal.nextCursor = 'older';
  const older = '**/api/v1/me/games?view=archive&cursor=older';
  await page.route(older, route => route.fulfill({ json: { items: [], nextCursor: null } }));
  await page.route(older, route => route.fulfill({ status: 500, json: { code: 'INTERNAL_ERROR' } }), { times: 1 });
  await page.route('**' + northPath, route => route.fulfill({ status: 404, json: { code: 'NOT_FOUND' } }));

  await page.goto('/');
  await archiveView(page).tap();
  await page.getByRole('button', { name: 'Показать ещё' }).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить архив');
  await expect(page.getByRole('article')).toHaveCount(2);
  const retried = page.waitForResponse(response => response.url().endsWith('?view=archive&cursor=older') && response.ok());
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await retried;
  await expect(page.getByRole('alert')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Показать ещё' })).toHaveCount(0);
  await expect(page.getByRole('article')).toHaveCount(2);

  await page.getByRole('button', { name: 'Зимний квиз' }).tap();
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  await expect(page.getByRole('article')).toHaveCount(0);
  await expect(page.getByRole('navigation')).toHaveCount(0);
});

test('refreshes both archive pages on poll and resume, replacing stale results and permissions', async ({ page }) => {
  await page.clock.install();
  const { personal } = await serveArchive(page);
  const [north, cancelled] = personal.items;
  const older = structuredClone(north);
  older.game.gameId = '00000000-0000-4000-8000-000000000057';
  older.game.conditions.title = 'Прошлый сезон';
  older.game.conditions.startsAt = '2025-11-30T16:30:00Z';
  let cursor = 'first';
  await page.route('**/api/v1/me/games?view=archive', route =>
    route.fulfill({ json: { ...personal, nextCursor: cursor } }));
  await page.route('**/api/v1/me/games?view=archive&cursor=*', route => {
    expect(new URL(route.request().url()).searchParams.get('cursor')).toBe(cursor);
    return route.fulfill({ json: { items: [north, older], nextCursor: null } });
  });

  await page.goto('/');
  await archiveView(page).tap();
  await page.getByRole('button', { name: 'Показать ещё' }).tap();
  await expect(page.getByRole('article')).toHaveCount(3);
  const results = page.getByRole('button', { name: /Внести итоги|Изменить итоги/ });
  await expect(results).toHaveCount(2);
  cursor = 'second';
  north.game.canEditResult = false;
  north.game.result = null;
  older.game.result!.score = 55;
  await page.clock.runFor(15000);
  const first = page.getByRole('article', { name: north.game.conditions.title });
  const second = page.getByRole('article', { name: older.game.conditions.title });
  await expect(second).toContainText('Баллы · 55');
  await expect(first).not.toContainText('Баллы');
  await expect(results).toHaveCount(1);

  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  personal.items = [north];
  older.game.canEditResult = false;
  older.game.result = null;
  await page.clock.runFor(30000);
  await expect(second).toContainText('Баллы · 55');
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await expect(page.getByText(cancelled.game.conditions.title)).toHaveCount(0);
  await expect(page.getByRole('article')).toHaveCount(2);
  await expect(second).not.toContainText('Баллы');
  await expect(results).toHaveCount(0);
});

test('keeps archive details on a transient refresh failure, retries and clears them on access loss', async ({ page }) => {
  await page.clock.install();
  const { north } = await serveArchive(page);
  await page.goto('/');
  await archiveView(page).tap();
  await page.getByRole('button', { name: north.game.conditions.title }).tap();
  const snapshot = page.getByRole('region', { name: 'Запись на момент старта' });
  await expect(snapshot).toBeVisible();
  await page.route('**' + northPath, route => route.fulfill({ status: 500 }), { times: 1 });
  await page.clock.runFor(15000);
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить игру');
  await expect(snapshot).toBeVisible();
  north.game.result!.score = 51;
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByText('Баллы · 51')).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);
  await page.route('**' + northPath, route => route.fulfill({ status: 403, json: { code: 'ROLE_REQUIRED' } }));
  await page.clock.runFor(15000);
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  await expect(snapshot).toHaveCount(0);
  await expect(page.getByRole('article')).toHaveCount(0);
});

test('resets empty archive team filters on both tabs without returning to the schedule', async ({ page }) => {
  const { personal, teams } = await serveArchive(page);
  personal.items = personal.items.filter(entry => entry.game.teamId === bridgesId);
  teams.items = teams.items.filter(game => game.teamId === bridgesId);
  teams.nextCursor = null;
  await page.goto('/');
  await archiveView(page).tap();
  const team = page.getByRole('combobox', { name: 'Команда' });
  for (const tab of ['mine', 'all']) {
    if (tab === 'all') await all(page).tap();
    await team.selectOption(northId);
    await expect(page.getByRole('button', { name: 'К расписанию' })).toBeVisible();
    await page.getByRole('button', { name: 'Сбросить фильтры' }).tap();
    await expect(team).toHaveValue('');
    await expect(page.getByRole('article', { name: 'Декабрьская отмена' })).toBeVisible();
    await expect(archiveView(page)).toHaveAttribute('aria-pressed', 'true');
  }
});

test('finishes slow archive pagination across profile polls and aborts it in the background', async ({ page }) => {
  await page.clock.install();
  const { teams } = await serveArchive(page);
  const profile = structuredClone(me);
  await page.route('**/api/v1/me', route => route.fulfill({ json: profile }));
  const requests: number[] = [];
  let slow = false;
  let release!: () => void;
  await page.route('**/api/v1/games?view=archive*', async route => {
    const index = Number(new URL(route.request().url()).searchParams.get('cursor'));
    requests.push(index);
    if (slow) await new Promise<void>(resolve => { release = resolve; });
    await route.fulfill({ json: {
      items: [teams.items[index]], nextCursor: index < 2 ? String(index + 1) : null,
    } });
  });

  await page.goto('/');
  await all(page).tap();
  const team = page.getByRole('combobox', { name: 'Команда' });
  await team.selectOption('');
  await archiveView(page).tap();
  const more = page.getByRole('button', { name: 'Показать ещё' });
  await more.tap();
  await expect(page.getByRole('article')).toHaveCount(2);

  slow = true;
  await page.clock.runFor(12000);
  await more.tap();
  await expect.poll(() => requests.length).toBe(3);
  profile.teams[0].teamName = 'Обновлённый Север';
  await page.clock.runFor(6000);
  await expect(team).toContainText('Обновлённый Север');
  release();
  await expect(page.getByRole('article')).toHaveCount(3);
  await expect(page.getByText('Загружаем архив…')).toHaveCount(0);

  teams.items[2].conditions.title = 'Свежие итоги';
  await page.clock.runFor(15000);
  for (let i = 0; i < 3; i++) {
    await expect.poll(() => requests.length).toBe(4 + i);
    await page.clock.runFor(6000);
    release();
  }
  await expect(page.getByText('Свежие итоги')).toBeVisible();
  expect(requests).toEqual([0, 1, 2, 0, 1, 2]);

  await page.clock.runFor(15000);
  await expect.poll(() => requests.length).toBe(7);
  const aborted = page.waitForEvent('requestfailed', req => req.url().includes('view=archive'));
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  release();
  await aborted;
  await page.clock.runFor(30000);
  expect(requests).toHaveLength(7);
  slow = false;
  teams.items[2].conditions.title = 'После паузы';
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await expect(page.getByText('После паузы')).toBeVisible();
});
