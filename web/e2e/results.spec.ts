import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import conflict from '../../contracts/examples/conflict.json' with { type: 'json' };
import invalidResult from '../../contracts/examples/invalid-result.json' with { type: 'json' };
import noResult from '../../contracts/examples/no-result.json' with { type: 'json' };
import result from '../../contracts/examples/result.json' with { type: 'json' };
import saveEdit from '../../contracts/examples/save-edit.json' with { type: 'json' };
import saveFirst from '../../contracts/examples/save-first.json' with { type: 'json' };
import teamsOnly from '../../contracts/examples/teams-only.json' with { type: 'json' };
import zeroAttendance from '../../contracts/examples/zero-attendance.json' with { type: 'json' };
import zeroScore from '../../contracts/examples/zero-score.json' with { type: 'json' };
import { csrfToken, me, mockTelegram } from './telegram';

const { game, snapshot } = noResult;
const path = `/api/v1/teams/${game.teamId}/games/${game.gameId}`;
const outcome = (page: Page) => page.getByRole('region', { name: 'Итоги игры' });
const card = (page: Page) => page.getByRole('article', { name: game.conditions.title });
const save = (page: Page) => page.getByRole('button', { name: 'Сохранить итоги' });
const enter = (page: Page) => page.getByRole('button', { name: 'Внести итоги' });
const edit = (page: Page) => page.getByRole('button', { name: 'Изменить итоги' });
const back = (page: Page) => page.getByRole('button', { name: 'К архиву' });
const score = (page: Page) => page.getByRole('textbox', { name: 'Баллы', exact: true });
const place = (page: Page) => page.getByRole('textbox', { name: 'Место', exact: true });
const total = (page: Page) => page.getByRole('textbox', { name: 'Всего команд', exact: true });
const person = (page: Page, name: string) => page.getByRole('checkbox', { name, exact: true });
const checked = (page: Page) => page.getByRole('checkbox', { checked: true });
const participantLabel = ({ displayName, memberId }: Schema['Participant']) =>
  memberId === null ? `${displayName} · легионер` : displayName;

type Reply =
  | { request: Schema['SaveResult']; result: Schema['Result'] }
  | { request: Schema['SaveResult']; error: 409 | 422; current?: Schema['Result'] };

function requestFor(saved: Schema['Result'], expectedVersion = 0): Schema['SaveResult'] {
  const { score, place, totalTeams, attendedRegistrationIds } = saved;
  return { score, place, totalTeams, attendedRegistrationIds, expectedVersion };
}

async function serveResults(page: Page, replies: Reply[], initial: Schema['Result'] | null = null, profile = me) {
  let latest = initial;
  let listResult = initial;
  const requests: Schema['SaveResult'][] = [];
  const detailReads: (Schema['Result'] | null)[] = [];
  const keys = new Set<string>();
  let canEditResult = true;
  const currentGame = (result: Schema['Result'] | null) => ({ ...game, result, canEditResult });

  await mockTelegram(page);
  await page.route('**/api/v1/me', route => route.fulfill({ json: profile }));
  await page.route('**/api/v1/me/games?view=archive', route => route.fulfill({
    json: { items: [{ game: currentGame(listResult), overlaps: [] }], nextCursor: null },
  }));
  await page.route('**' + path, route => {
    detailReads.push(latest);
    return route.fulfill({ json: { ...noResult, game: currentGame(latest) } });
  });
  await page.route('**' + path + '/result', route => {
    const request = route.request();
    expect(request.method()).toBe('PUT');
    expect(request.headers()['x-csrf-token']).toBe(csrfToken);
    const key = request.headers()['idempotency-key'];
    expect(key).toBeTruthy();
    expect(keys.has(key)).toBe(false);
    keys.add(key);
    const body = request.postDataJSON();
    const reply = replies[requests.length];
    requests.push(body);
    expect(body).toEqual(reply.request);
    if ('result' in reply) {
      latest = listResult = reply.result;
      return route.fulfill({ json: reply.result });
    }
    if (reply.current) latest = listResult = reply.current;
    return route.fulfill({ status: reply.error, json: reply.error === 409 ? conflict : invalidResult });
  });

  await page.goto('/');
  await page.getByRole('button', { name: 'Архив', exact: true }).tap();
  await expect(card(page)).toBeVisible();
  return {
    requests, detailReads,
    setLatest: (result: Schema['Result']) => { latest = result; },
    revoke: () => { canEditResult = false; listResult = latest; },
  };
}

for (const refresh of ['poll', 'resume'] as const) {
  test(`rechecks game permissions on ${refresh} even for an unchanged PLAYER membership`, async ({ page }) => {
    await page.clock.install();
    const profile = structuredClone(me);
    Object.assign(profile.teams[0], { role: 'PLAYER', canManageTeam: false });
    const { requests, setLatest, revoke } = await serveResults(page, [], null, profile);
    await enter(page).tap();
    await score(page).fill('51');
    if (refresh === 'resume') await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    setLatest(result);
    revoke();
    if (refresh === 'resume') await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    else await page.clock.runFor(15000);
    await expect(outcome(page)).toContainText('Баллы · 48,5');
    await expect(save(page)).toHaveCount(0);
    await expect(edit(page)).toHaveCount(0);
    await back(page).tap();
    await expect(card(page)).toContainText('Баллы · 48,5');
    await expect(edit(page)).toHaveCount(0);
    expect(requests).toHaveLength(0);
  });
}

for (const change of ['role', 'removal', 'addition', 'replacement']) {
  test(`retains the draft and original version after a different team's membership change: ${change}`, async ({ page }) => {
    await page.clock.install();
    const profile = structuredClone(me);
    if (change === 'addition') profile.teams.pop();
    const updated = { ...result, version: 3, score: 60 };
    const draft = { ...result, score: 55, attendedRegistrationIds: result.attendedRegistrationIds.slice(1) };
    const { requests, detailReads, setLatest } = await serveResults(page, [
      { request: requestFor(draft, result.version), error: 409, current: updated },
    ], result, profile);
    await edit(page).tap();
    await score(page).fill('55');
    await person(page, 'Дима').tap();
    setLatest(updated);
    if (change === 'removal') profile.teams.splice(1, 1);
    if (change === 'addition') profile.teams.push(me.teams[1]);
    if (change === 'replacement') profile.teams[1].memberId = '00000000-0000-4000-8000-000000000033';
    if (change === 'role') Object.assign(profile.teams[1], { role: 'CAPTAIN', canManageTeam: true });
    await page.clock.runFor(15000);
    await expect.poll(() => detailReads.length).toBe(2);
    await expect(score(page)).toHaveValue('55');
    await expect(person(page, 'Дима')).not.toBeChecked();
    await save(page).tap();
    await expect(page.getByText('Итоги изменились', { exact: false })).toBeVisible();
    await expect(score(page)).toHaveValue('60');
    expect(requests).toHaveLength(1);
  });
}

test('keeps unsaved results and blocks writes if a permissions refresh fails', async ({ page }) => {
  await page.clock.install();
  const { requests } = await serveResults(page, []);
  await enter(page).tap();
  await score(page).fill('51');
  await page.route('**' + path, route => route.fulfill({ status: 500 }), { times: 1 });
  await page.clock.runFor(15000);
  await expect(page.getByRole('alert')).toContainText('Не удалось проверить право');
  await expect(save(page)).toBeDisabled();
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(save(page)).toBeEnabled();
  await expect(score(page)).toHaveValue('51');
  expect(requests).toHaveLength(0);
});

for (const change of ['removal', 'replacement']) {
  test(`clears the editor and cached games on the game's own membership ${change}`, async ({ page }) => {
    await page.clock.install();
    const profile = structuredClone(me);
    const { requests, detailReads } = await serveResults(page, [], null, profile);
    await enter(page).tap();
    await score(page).fill('55');
    if (change === 'removal') profile.teams.shift();
    else profile.teams[0].memberId = '00000000-0000-4000-8000-000000000033';
    // Even when the new list is unavailable, the old one must be gone.
    await page.route('**/api/v1/me/games?view=archive', route => route.fulfill({ status: 500 }), { times: 1 });
    await page.clock.runFor(15000);
    await expect(page.getByRole('alert')).toContainText('Не удалось загрузить архив');
    await expect(save(page)).toHaveCount(0);
    await expect(page.getByText(game.conditions.title)).toHaveCount(0);
    expect(detailReads).toHaveLength(1);
    expect(requests).toHaveLength(0);
    await page.getByRole('button', { name: 'Повторить' }).tap();
    if (change === 'removal') await expect(page.getByText('В архиве пока нет игр')).toBeVisible();
    else await expect(enter(page)).toBeVisible();
  });
}

test('restarts pagination on return without showing cached games of a former team', async ({ page }) => {
  await page.clock.install();
  const profile = structuredClone(me);
  const { detailReads } = await serveResults(page, [], null, profile);
  const other = { ...game, teamId: profile.teams[1].teamId, canEditResult: false,
    conditions: { ...game.conditions, title: 'Игра другой команды' } };
  const more = page.getByRole('button', { name: 'Показать ещё' });
  const cursors: (string | null)[] = [];
  let release!: () => void;
  const delayed = new Promise<void>(resolve => { release = resolve; });
  await page.route('**/api/v1/me/games?view=archive*', async route => {
    const cursor = new URL(route.request().url()).searchParams.get('cursor');
    cursors.push(cursor);
    if (profile.teams.length === 1) await delayed;
    const items = [{ game: cursor ? other : game, overlaps: [] }];
    const nextCursor = cursor ? null : profile.teams.length === 1 ? 'new' : 'old';
    await route.fulfill({ json: { items, nextCursor } });
  });
  await page.clock.runFor(15000);
  await more.tap();
  await expect(page.getByText(other.conditions.title)).toBeVisible();
  await enter(page).tap();
  await score(page).fill('55');
  profile.teams.pop();
  await page.clock.runFor(15000);
  await expect.poll(() => detailReads.length).toBe(2);
  await back(page).tap();
  await expect(page.getByText('Загружаем архив…')).toBeVisible();
  await expect(page.getByRole('article')).toHaveCount(0);
  release();
  await expect(enter(page)).toBeFocused();
  await expect(more).toBeVisible();
  await more.tap();
  await expect(more).toHaveCount(0);
  await expect(page.getByText(other.conditions.title)).toHaveCount(0);
  expect(cursors).toEqual([null, 'old', null, 'new']);
});

for (const colorScheme of ['light', 'dark'] as const) {
  test(`defaults to eight including the guest, discards a draft and saves in two taps at 320 px (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    const full = { ...zeroAttendance, attendedRegistrationIds: snapshot.lineup.main.map(person => person.registrationId) };
    const { requests } = await serveResults(page, [{ request: requestFor(full), result: full }]);

    await enter(page).tap();
    await expect(page.getByRole('heading', { name: 'Итоги игры' })).toBeFocused();
    await expect(page.getByRole('form').getByText(game.teamName, { exact: true })).toBeVisible();
    await expect(page.getByRole('heading', { name: game.conditions.title })).toBeVisible();
    await expect(page.locator('form time')).toHaveAttribute('datetime', game.conditions.startsAt);
    await expect(page.getByText('Пришли: 8', { exact: true })).toBeVisible();
    await expect(checked(page)).toHaveCount(8);
    await expect(person(page, 'Саша · легионер')).toBeChecked();
    const reserve = page.getByRole('group', { name: 'Резерв' });
    await expect(reserve.getByRole('checkbox')).toHaveCount(2);
    await expect(reserve.getByRole('checkbox', { checked: false })).toHaveCount(2);
    await expect(save(page)).toBeInViewport();
    expect(await page.locator('.shell').evaluate(shell => shell.scrollWidth)).toBe(320);
    await expect(score(page)).toHaveCSS('background-color', colorScheme === 'light' ? 'rgb(247, 247, 252)' : 'rgb(25, 25, 36)');

    await person(page, 'Юля').tap();
    await expect(page.getByText('Пришли: 7', { exact: true })).toBeVisible();
    await back(page).tap();
    expect(requests).toHaveLength(0);
    await expect(enter(page)).toBeFocused();
    await card(page).getByRole('button', { name: game.conditions.title }).tap();
    await expect(outcome(page)).toContainText('Явка пока не подтверждена');
    await back(page).tap();

    await enter(page).tap();
    await save(page).tap();
    await expect(outcome(page)).toContainText('Явка · 8');
    await expect(outcome(page)).toContainText('Саша · легионер');
    await back(page).tap();
    await expect(card(page)).toContainText('Явка · 8');
    expect(requests).toHaveLength(1);
  });
}

test('saves a missed player and decimal score, then confirms a substitute without changing the snapshot', async ({ page }) => {
  const first: Schema['Result'] = { ...zeroAttendance, score: saveFirst.score, place: saveFirst.place,
    attendedRegistrationIds: saveFirst.attendedRegistrationIds };
  await serveResults(page, [{ request: saveFirst, result: first }, { request: saveEdit, result }]);

  await card(page).getByRole('button', { name: game.conditions.title }).tap();
  await enter(page).tap();
  await person(page, 'Юля').tap();
  await score(page).fill('48,5');
  await place(page).fill('3');
  await save(page).tap();
  await expect(outcome(page)).toContainText('3-е место');
  await expect(outcome(page)).toContainText('Баллы · 48,5');
  await expect(outcome(page)).toContainText('Явка · 7');
  await expect(outcome(page)).not.toContainText('Юля');
  await back(page).tap();
  await expect(card(page)).toContainText('3-е место');

  await edit(page).tap();
  await expect(score(page)).toHaveValue('48,5');
  await expect(place(page)).toHaveValue('3');
  await expect(total(page)).toHaveValue('');
  await expect(person(page, 'Юля')).not.toBeChecked();
  await person(page, 'Лена').tap();
  await score(page).fill('48.5');
  await total(page).fill('25');
  await save(page).tap();
  await expect(outcome(page)).toContainText('3-е место из 25');
  await expect(outcome(page)).toContainText('Явка · 8');
  await expect(outcome(page)).toContainText('Лена');
  const original = page.getByRole('region', { name: 'Запись на момент старта' });
  await expect(original.locator('ul li')).toHaveText(snapshot.lineup.main.map(participantLabel));
  await expect(original.locator('ol li')).toHaveText(['Лена', 'Лиза']);
  await back(page).tap();
  await expect(card(page)).toContainText('3-е место из 25');

  await page.reload();
  await page.getByRole('button', { name: 'Архив', exact: true }).tap();
  await expect(card(page)).toContainText('3-е место из 25');
});

test('validates independent fields and saves zero attendance and zero score', async ({ page }) => {
  const zero = { ...zeroScore, attendedRegistrationIds: [], version: 2 };
  const { requests } = await serveResults(page, [
    { request: requestFor(zeroAttendance), result: zeroAttendance },
    { request: requestFor(zero, 1), result: zero },
  ]);
  await enter(page).tap();
  await score(page).fill('-0,5');
  await place(page).fill('0');
  await total(page).fill('2.5');
  await save(page).tap();
  for (const field of [score(page), place(page), total(page)]) {
    await expect(field).toHaveAttribute('aria-invalid', 'true');
  }
  await expect(score(page)).toBeFocused();
  await score(page).clear();
  await place(page).fill('3');
  await total(page).fill('2');
  await save(page).tap();
  await expect(place(page)).toBeFocused();
  await expect(page.getByText('Место не может быть больше числа команд')).toBeVisible();
  await expect(score(page)).not.toHaveAttribute('aria-invalid', 'true');
  await total(page).fill('0');
  await save(page).tap();
  await expect(total(page)).toBeFocused();
  expect(requests).toHaveLength(0);

  await place(page).clear();
  await total(page).clear();
  for (const participant of snapshot.lineup.main) await person(page, participantLabel(participant)).tap();
  await expect(page.getByText('Пришли: 0', { exact: true })).toBeVisible();
  await save(page).tap();
  await expect(outcome(page)).toContainText('Явка · 0');
  await expect(outcome(page)).toContainText('Никто не пришёл');
  await edit(page).tap();
  await expect(checked(page)).toHaveCount(0);
  await score(page).fill('0');
  await save(page).tap();
  await expect(outcome(page)).toContainText('Баллы · 0');
});

test('reloads a conflict, blocks saving until refresh succeeds and applies only confirmed data to the archive', async ({ page }) => {
  const stale = { ...result, version: 3 };
  const current = { ...teamsOnly, version: 4 };
  const saved = { ...current, score: 55, version: 5 };
  const { requests, detailReads, setLatest } = await serveResults(page, [
    { request: { ...requestFor(stale, 3), score: 55 }, error: 409, current },
    { request: requestFor(saved, 4), result: saved },
  ], result);
  setLatest(stale);
  await edit(page).tap();
  await expect(score(page)).toHaveValue('48,5');
  await page.route('**' + path, route => route.fulfill({ status: 503 }), { times: 1 });
  await score(page).fill('55');
  await save(page).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить актуальные итоги');
  await expect(save(page)).toHaveCount(0);
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByText('Итоги изменились', { exact: false })).toBeVisible();
  await expect(score(page)).toHaveValue('');
  await expect(place(page)).toHaveValue('');
  await expect(total(page)).toHaveValue('25');
  await expect(checked(page)).toHaveCount(current.attendedRegistrationIds.length);
  expect(detailReads.map(result => result?.version)).toEqual([3, 4]);
  expect(requests).toHaveLength(1);

  await back(page).tap();
  await expect(card(page)).toContainText('Всего команд — 25');
  await expect(card(page)).not.toContainText('Баллы');
  await card(page).getByRole('button', { name: game.conditions.title }).tap();
  await expect(outcome(page)).toContainText('Всего команд — 25');
  await edit(page).tap();
  await score(page).fill('55');
  await save(page).tap();
  await expect(outcome(page)).toContainText('Баллы · 55');
  await back(page).tap();
  await expect(card(page)).toContainText('Баллы · 55');
});

test('shows a server field error and keeps the draft for correction', async ({ page }) => {
  const full = { ...zeroAttendance, attendedRegistrationIds: snapshot.lineup.main.map(person => person.registrationId) };
  await serveResults(page, [
    { request: { ...requestFor(full), place: 3 }, error: 422 },
    { request: { ...requestFor(full), place: 2 }, result: { ...full, place: 2 } },
  ]);
  await enter(page).tap();
  await place(page).fill('3');
  await save(page).tap();
  await expect(page.getByText('Место больше числа команд')).toBeVisible();
  await expect(place(page)).toHaveValue('3');
  await expect(place(page)).toBeFocused();
  await expect(checked(page)).toHaveCount(8);
  await place(page).fill('2');
  await save(page).tap();
  await expect(outcome(page)).toContainText('2-е место');
});
