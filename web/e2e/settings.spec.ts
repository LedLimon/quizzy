import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
import detail from '../../contracts/examples/game.json' with { type: 'json' };

const [north, south] = me.teams;
const defaults: Schema['Defaults'] = {
  minToBook: 4, capacity: 8, deadlineMinutesBeforeStart: 90, waitlistEnabled: true,
  showAddress: true, showPrice: false, reminders: { localTime: '12:00', dayBefore: false, twoHoursBefore: true },
};
function settings(city: string): Schema['Settings'] {
  return {
    city, timeZone: 'Europe/Moscow', providers: [], favoriteOrganizers: [], favoriteLeagues: [],
    defaults, version: 3, pin: { canPin: true, status: 'FAILED', scheduleRevision: 7,
      renderedRevision: 6, lastSuccessAt: '2026-12-21T11:25:00Z' },
  };
}

const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });
async function openCaptains(page: Page) {
  await button(page, 'Настройки').tap();
  await button(page, 'Назначить капитанов').tap();
}

const dialog = (page: Page) => page.getByRole('dialog');
function gate() {
  let resolve!: () => void;
  const promise = new Promise<void>(done => { resolve = done; });
  return { promise, resolve };
}
async function fits(page: Page) {
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
}

async function start(page: Page) {
  await page.clock.setFixedTime(new Date('2026-12-22T06:00:00Z'));
  await mockTelegram(page);
  const admin = { ...south, role: 'ADMIN', canChangeRoles: true, canDisconnect: true, canManageTeam: true };
  const profile = { ...me, teams: [north, admin] };
  const configs = new Map([[north.teamId, settings('Москва')], [south.teamId, settings('Казань')]]);
  const writes: { team: string; path: string; method: string; body: unknown; key: string }[] = [];
  await page.route('**/api/v1/me', route => route.fulfill({ json: profile }));
  await page.route('**/api/v1/teams/**', route => {
    const req = route.request();
    const [, team, path] = new URL(req.url()).pathname.match(/teams\/([^/]+)\/(.+)/)!;
    const config = configs.get(team)!;
    if (req.method() !== 'GET') {
      expect(req.headers()['x-csrf-token']).toBe(csrfToken);
      const key = req.headers()['idempotency-key'];
      expect(key).toBeTruthy();
      const body = req.postDataJSON();
      writes.push({ team, path, method: req.method(), body, key });
      if (path === 'settings') {
        const { expectedVersion, disconnect, ...update } = body;
        if (disconnect) profile.teams = [north];
        Object.assign(config, update, { version: expectedVersion + 1 });
        return route.fulfill({ json: config });
      }
      if (path.startsWith('templates/')) {
        const { expectedVersion, ...template } = body;
        return route.fulfill({ json: { ...template, key: decodeURIComponent(path.slice(10)), version: expectedVersion + 1 } });
      }
      if (path.startsWith('members/')) return route.fulfill({ json: {
        memberId: path.slice(8), displayName: 'Юля', role: body.role, version: body.expectedVersion + 1,
      } });
      if (path.startsWith('games/')) return route.fulfill({ json: detail });
    }
    if (path === 'settings') return route.fulfill({ json: config });
    if (path === 'templates') return route.fulfill({ json: { items: [] } });
    if (path === 'members') {
      const current = profile.teams.find(t => t.teamId === team)!;
      return route.fulfill({ json: { items: [
        { memberId: current.memberId, displayName: 'Дима', role: current.role, version: 1 },
        { memberId: detail.lineup.main[1].memberId, displayName: 'Юля', role: 'PLAYER', version: 4 },
      ] } });
    }
    if (path === 'manage/games') return route.fulfill({ json: { items: [detail.game] } });
    return route.abort();
  });
  await page.goto('/');
  await button(page, 'Все игры').tap();
  return { writes, configs, profile };
}

test('выбор города, избранной лиги и времени без ручного ввода', async ({ page }) => {
  const { writes } = await start(page);
  await button(page, 'Настройки').tap();
  await button(page, 'Команда и игры').tap();
  await button(page, 'Варианты · Город').tap();
  await page.getByRole('option', { name: 'Санкт-Петербург' }).tap();
  await page.getByLabel('Добавить лигу').selectOption('Открытая лига');
  await page.getByLabel('Добавить лигу').selectOption('ТОП-ЛИГА');
  await button(page, 'Выбрать · Местное время').tap();
  await page.getByLabel('Часы').selectOption('23');
  await page.getByLabel('Минуты').selectOption('59');
  await button(page, 'Готово · 23:59').tap();
  await fits(page);
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page)).toContainText('Настройки сохранены');
  expect(writes[0].body).toMatchObject({
    city: 'Санкт-Петербург', favoriteLeagues: ['Открытая лига', 'ТОП-ЛИГА'],
    defaults: { reminders: { localTime: '23:59' } },
  });
});

test('через «Все игры» настройки и права изолированы по командам', async ({ page }) => {
  const { writes } = await start(page);
  await button(page, 'Настройки').tap();
  await expect(dialog(page)).toContainText('Север');
  await expect(dialog(page)).toContainText('Капитан');
  await fits(page);
  await expect(button(page, 'Отключить чат')).toHaveCount(0);
  await button(page, 'Команда и игры').tap();
  await fits(page);
  await page.getByLabel('Часовой пояс').fill('Asia/Omsk');
  await page.getByLabel('Избранные лиги').fill('Лига 1\nКубок');
  await page.getByLabel('Минимум для брони').fill('9');
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Лимит');
  expect(writes).toHaveLength(0);
  await page.getByLabel('Минимум для брони').fill('5');
  await page.getByLabel('Показывать цену').check();
  await page.getByLabel('В день игры').uncheck();
  await page.getByLabel('Срок заявки').fill('');
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page)).toContainText('Настройки сохранены');
  expect(writes).toHaveLength(1);
  expect(writes[0]).toMatchObject({ team: north.teamId, method: 'PATCH', path: 'settings', body: {
    expectedVersion: 3, timeZone: 'Asia/Omsk', favoriteLeagues: ['Лига 1', 'Кубок'],
    defaults: { ...defaults, showPrice: true, minToBook: 5, deadlineMinutesBeforeStart: null,
      reminders: { ...defaults.reminders, localTime: null } },
  } });
  await button(page, '‹ Все игры').tap();
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await button(page, 'Настройки').tap();
  await expect(dialog(page)).toContainText('Мосты');
  await expect(button(page, 'Отключить чат')).toBeVisible();
  await button(page, 'Команда и игры').tap();
  await expect(page.getByLabel('Город')).toHaveValue('Казань');
  await expect(page.getByLabel('Часовой пояс')).toHaveValue('Europe/Moscow');
  await page.getByLabel('Город').fill('Тула');
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page)).toContainText('Настройки сохранены');
  expect(writes[1]).toMatchObject({ team: south.teamId, body: { expectedVersion: 3, city: 'Тула', defaults } });
});

for (const { scenario, stale, restored } of [
  { scenario: 'недоступен', stale: false, restored: false },
  { scenario: 'устарел', stale: true, restored: false },
  { scenario: 'обновился после ошибки', stale: false, restored: true },
  { scenario: 'обновился после старого ответа', stale: true, restored: true },
]) {
  test('пояс новой игры, если профиль ' + scenario, async ({ page }) => {
    await page.clock.install();
    const { profile, configs } = await start(page);
    await button(page, 'Настройки').tap();
    await button(page, 'Команда и игры').tap();
    await page.getByLabel('Часовой пояс').fill('Asia/Omsk');
    await page.route('**/api/v1/me', route => stale
      ? route.fulfill({ json: { ...profile, teams: [{ ...north, teamName: 'Новый Север' }] } })
      : route.fulfill({ status: 500, json: { code: 'INTERNAL_ERROR' } }), { times: 1 });
    await button(page, 'Сохранить настройки').tap();
    await expect(dialog(page)).toContainText('Настройки сохранены');
    await button(page, '‹ Все игры').tap();
    if (stale) await expect(page.getByLabel('Команда', { exact: true })).toContainText('Новый Север');
    else await expect(page.getByRole('alert')).toContainText('Не удалось обновить профиль');

    const config = configs.get(north.teamId)!;
    if (restored) {
      // Another captain has restored the old zone before the next profile poll.
      config.timeZone = north.timeZone;
      config.version++;
      profile.teams = [{ ...north, teamName: 'Север после опроса' }];
      await page.clock.runFor(15000);
      await expect(page.getByLabel('Команда', { exact: true })).toContainText('Север после опроса');
    }

    const path = '**/api/v1/teams/' + north.teamId;
    await page.route(path + '/games', route => route.fulfill({ status: 201, json: { ...detail, game: {
      ...detail.game, status: 'DRAFT', timeZone: config.timeZone,
      conditions: { ...detail.game.conditions, startsAt: route.request().postDataJSON().fields.startsAt },
    } } }));
    const range = page.waitForRequest(path + '/manage/games?*');
    await button(page, 'Управление').tap();
    await button(page, '＋ Игра').tap();
    await button(page, 'Создать вручную').tap();
    await page.getByLabel('Название', { exact: true }).fill('Вечерний квиз');
    await page.getByLabel('Начало', { exact: true }).fill('24.12.2026 20:00');
    await page.getByLabel('Площадка', { exact: true }).fill('Клуб');
    await page.getByLabel('Адрес', { exact: true }).fill('ул. Мира, 1');
    const draft = page.waitForRequest(path + '/games');
    await button(page, 'Сохранить черновик').tap();
    await expect(dialog(page)).toContainText('Черновик сохранён');
    expect((await draft).postDataJSON().fields.startsAt)
      .toBe(restored ? '2026-12-24T17:00:00.000Z' : '2026-12-24T14:00:00.000Z');
    expect(new URL((await range).url()).searchParams.get('from'))
      .toBe(restored ? '2026-12-21T21:00:00.000Z' : '2026-12-21T18:00:00.000Z');
  });
}

test('по ссылке новой команды можно сразу открыть назначение и отложить его', async ({ page }) => {
  const { profile, writes } = await start(page);
  profile.suggestedTeamId = south.teamId;
  await page.route('**/api/v1/me/games', route => route.fulfill({ json: { items: [], nextCursor: null } }));
  await page.reload();
  await button(page, 'Назначить капитанов · Мосты').tap();
  await expect(dialog(page)).toContainText('Мосты');
  await button(page, 'Выбрать всех').tap();
  await button(page, '‹ Мои игры').tap();
  await expect(dialog(page)).toHaveCount(0);
  await button(page, 'Все игры').tap();
  await openCaptains(page);
  await expect(dialog(page)).toContainText('Выбрано 0 из 1');
  expect(writes).toHaveLength(0);
});

test('первый вход: обновление из чата сохраняет исключения и не выдаёт права новым игрокам', async ({ page }) => {
  await page.clock.install();
  const { profile, writes } = await start(page);
  profile.suggestedTeamId = south.teamId;
  await page.route('**/api/v1/me/games', route => route.fulfill({ json: { items: [], nextCursor: null } }));
  // Imported players have the same API fields as players who opened Quizzy.
  const imported = { memberId: '00000000-0000-4000-8000-000000000033', displayName: 'Нина', role: 'PLAYER', version: 1 };
  const people = [
    { memberId: south.memberId, displayName: 'Дима', role: 'ADMIN', version: 1 },
    imported,
    { memberId: 'excluded', displayName: 'Петя', role: 'PLAYER', version: 3 },
    { memberId: 'bot', displayName: 'Бот', role: 'PLAYER', version: 1, isBot: true },
  ];
  await page.route('**/teams/' + south.teamId + '/members', route => {
    const req = route.request();
    if (req.method() === 'GET') return route.fulfill({ json: { items: people } });
    expect(req.method()).toBe('PATCH');
    expect(req.headers()['x-csrf-token']).toBe(csrfToken);
    writes.push({ team: south.teamId, method: req.method(), path: 'members', body: req.postDataJSON(),
      key: req.headers()['idempotency-key'] });
    Object.assign(imported, { role: 'CAPTAIN', version: 2 });
    return route.fulfill({ json: { items: [imported] } });
  });
  await page.reload();
  await button(page, 'Назначить капитанов · Мосты').tap();
  await expect(dialog(page)).toContainText('Telegram может показать не всех');
  await expect(dialog(page)).toContainText('открыть ссылку команды');
  await expect(dialog(page)).toContainText('Выбрано 0 из 2');
  await button(page, 'Выбрать всех').tap();
  const check = (name: string) => dialog(page).getByRole('checkbox', { name });
  await check('Петя').uncheck();
  people.unshift({ memberId: 'new', displayName: 'Аня', role: 'PLAYER', version: 1 });
  await page.clock.runFor(10000);
  await expect(check('Аня')).not.toBeChecked();
  await expect(check('Петя')).not.toBeChecked();
  await expect(check('Нина')).toBeChecked();
  await expect(dialog(page)).toContainText('Выбрано 1 из 3');
  await fits(page);
  await button(page, 'Проверить изменения · 1').tap();
  await expect(dialog(page)).toContainText('Станут капитанами · 1');
  await expect(dialog(page)).toContainText('Нина');
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить').tap();
  await expect(dialog(page)).toContainText('Список капитанов сохранён');
  expect(writes).toEqual([{ team: south.teamId, path: 'members', method: 'PATCH', key: expect.any(String),
    body: { changes: [{ memberId: imported.memberId, expectedVersion: 1, role: 'CAPTAIN' }] } }]);
  await button(page, '‹ Мои игры').tap();
  await button(page, 'Все игры').tap();
  await page.getByLabel('Команда', { exact: true }).selectOption(north.teamId);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  await expect(dialog(page)).toContainText('Юля');
  await expect(dialog(page)).not.toContainText('Нина');
});

test('настройки: пустой ответ, сбой и долгая загрузка не блокируют известный список', async ({ page }) => {
  await page.clock.install();
  const { writes } = await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  await expect(page.getByLabel('Роль · Юля')).toBeVisible();
  const path = '**/teams/' + south.teamId + '/members';
  const self = { memberId: south.memberId, displayName: 'Дима', role: 'ADMIN', version: 1 };
  const player = { memberId: 'p', displayName: 'Петя', role: 'PLAYER', version: 1 };
  const people = [self, player];
  await page.route(path, route => route.fulfill({ json: { items: people } }));
  await page.clock.runFor(10000);
  await expect(page.getByLabel('Роль · Петя')).toBeVisible();
  await page.route(path, route => route.fulfill({ json: { items: [] } }), { times: 1 });
  const empty = page.waitForResponse(path);
  await dialog(page).getByRole('button', { name: 'Назначить капитанов' }).tap();
  await empty;
  const check = page.getByRole('checkbox', { name: 'Петя' });
  await check.check();
  await page.route(path, route => route.fulfill({ status: 500, json: { code: 'INTERNAL_ERROR' } }), { times: 1 });
  await button(page, 'Обновить список').tap();
  await expect(dialog(page)).toContainText('Не удалось обновить список');
  await expect(check).toBeChecked();
  const slow = gate();
  await page.route(path, async route => {
    await slow.promise;
    await route.fulfill({ json: { items: [self] } });
  }, { times: 1 });
  const pending = page.waitForRequest(path);
  await button(page, 'Обновить список').tap();
  await pending;
  await button(page, 'Проверить изменения · 1').tap();
  await expect(button(page, 'Подтвердить')).toBeEnabled();
  slow.resolve();
  await expect(dialog(page).getByRole('alert')).toContainText('Проверьте выбор');
  await expect(button(page, 'Подтвердить')).toHaveCount(0);
  await expect(dialog(page)).toContainText('Пока нет участников');
  expect(writes).toHaveLength(0);
});

test('запоздалый ответ и выбор не переходят в другую команду или повторно открытый экран', async ({ page }) => {
  const { profile, writes } = await start(page);
  profile.teams[0] = { ...north, role: 'ADMIN', canChangeRoles: true };
  await page.reload();
  await button(page, 'Все игры').tap();
  await openCaptains(page);
  await button(page, 'Выбрать всех').tap();
  const path = '**/teams/' + north.teamId + '/members';
  const slow = gate();
  const sent = gate();
  await page.route(path, async route => {
    await slow.promise;
    await route.fulfill({ json: { items: [{ memberId: 'late', displayName: 'Поздний', role: 'PLAYER', version: 1 }] } });
    sent.resolve();
  }, { times: 1 });
  const pending = page.waitForRequest(path);
  await button(page, 'Обновить список').tap();
  await pending;
  await button(page, '‹ Настройки').tap();
  await button(page, '‹ Все игры').tap();
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await openCaptains(page);
  await expect(dialog(page)).toContainText('Выбрано 0 из 1');
  slow.resolve();
  await sent.promise;
  await expect(dialog(page)).toContainText('Мосты');
  await expect(page.getByRole('checkbox', { name: 'Юля' })).not.toBeChecked();
  await expect(dialog(page)).not.toContainText('Поздний');
  await button(page, '‹ Настройки').tap();
  await button(page, '‹ Все игры').tap();
  await page.getByLabel('Команда', { exact: true }).selectOption(north.teamId);
  await openCaptains(page);
  await expect(dialog(page)).toContainText('Выбрано 0 из 1');
  expect(writes).toHaveLength(0);
});

test('при отказе в доступе во время проверки изменений выбор закрывается', async ({ page }) => {
  await page.clock.install();
  const { writes } = await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await openCaptains(page);
  await button(page, 'Выбрать всех').tap();
  await button(page, 'Проверить изменения · 1').tap();
  await page.route('**/teams/' + south.teamId + '/members', route =>
    route.fulfill({ status: 403, json: { code: 'ROLE_REQUIRED' } }));
  await page.clock.runFor(10000);
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  await expect(dialog(page)).toHaveCount(0);
  expect(writes).toHaveLength(0);
});

test('недоступная проверка членства не подтверждает выдачу и не повторяет её при входе', async ({ page }) => {
  await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await openCaptains(page);
  await button(page, 'Выбрать всех').tap();
  await button(page, 'Проверить изменения · 1').tap();
  let attempts = 0;
  await page.route('**/teams/' + south.teamId + '/members', route => {
    if (route.request().method() === 'GET') return route.fallback();
    attempts++;
    return route.fulfill({ status: 503, json: { code: 'MEMBERSHIP_UNAVAILABLE' } });
  });
  await button(page, 'Подтвердить').tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось проверить членство');
  await expect(dialog(page)).toHaveCount(0);
  await button(page, 'Повторить').tap();
  await openCaptains(page);
  await expect(dialog(page)).toContainText('Выбрано 0 из 1');
  expect(attempts).toBe(1);
});

test('администратор выбирает всех с исключениями и видит изменения до сохранения', async ({ page }) => {
  await start(page);
  await button(page, 'Настройки').tap();
  await expect(button(page, 'Участники и роли')).toBeVisible();
  await expect(button(page, 'Назначить капитанов')).toHaveCount(0);
  await page.keyboard.press('Escape');
  const people = [
    { memberId: south.memberId, displayName: 'Дима', role: 'ADMIN', version: 1 },
    { memberId: 'a', displayName: 'Анна', role: 'CAPTAIN', version: 4 },
    { memberId: 'b', displayName: 'Борис', role: 'PLAYER', version: 2 },
    { memberId: 'c', displayName: 'Вера', role: 'PLAYER', version: 6 },
    { memberId: 'd', displayName: 'Глеб', role: 'PLAYER', version: 1 },
  ];
  const writes: Schema['CaptainChanges'][] = [];
  await page.route('**/teams/' + south.teamId + '/members', route => {
    const req = route.request();
    if (req.method() === 'GET') return route.fulfill({ json: { items: people } });
    expect(req.method()).toBe('PATCH');
    expect(req.headers()['x-csrf-token']).toBe(csrfToken);
    expect(req.headers()['idempotency-key']).toBeTruthy();
    const body: Schema['CaptainChanges'] = req.postDataJSON();
    writes.push(body);
    const items = body.changes.map(c => Object.assign(people.find(p => p.memberId === c.memberId)!,
      { role: c.role, version: c.expectedVersion + 1 }));
    return route.fulfill({ json: { items } });
  });
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await openCaptains(page);
  await expect(dialog(page)).toContainText('Выбрано 1 из 4');
  await fits(page);
  const check = (name: string) => dialog(page).getByRole('checkbox', { name });
  await expect(check('Дима')).toHaveCount(0);
  await expect(check('Анна')).toBeChecked();
  await button(page, 'Выбрать всех').tap();
  await check('Глеб').uncheck();
  await button(page, 'Проверить изменения · 2').tap();
  await expect(dialog(page)).toContainText('Борис, Вера');
  await expect(dialog(page)).not.toContainText('Глеб');
  await button(page, 'Вернуться к выбору').tap();
  await expect(check('Глеб')).not.toBeChecked();
  await check('Анна').uncheck();
  await button(page, 'Проверить изменения · 3').tap();
  await expect(dialog(page)).toContainText('Станут игроками · 1');
  await fits(page);
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить').tap();
  await expect(dialog(page)).toContainText('Список капитанов сохранён');
  expect(writes).toEqual([{ changes: [
    { memberId: 'a', expectedVersion: 4, role: 'PLAYER' },
    { memberId: 'b', expectedVersion: 2, role: 'CAPTAIN' },
    { memberId: 'c', expectedVersion: 6, role: 'CAPTAIN' },
  ] }]);
  await expect(dialog(page)).toContainText('Выбрано 2 из 4');
  await button(page, 'Снять все').tap();
  await check('Вера').check();
  await button(page, 'Проверить изменения · 1').tap();
  await button(page, 'Подтвердить').tap();
  await expect(dialog(page)).toContainText('Выбрано 1 из 4');
  expect(writes[1]).toEqual({ changes: [{ memberId: 'b', expectedVersion: 3, role: 'PLAYER' }] });
  await button(page, '‹ Настройки').tap();
  await button(page, '‹ Все игры').tap();
  await expect(dialog(page)).toHaveCount(0);
});

test('в настройках можно обновить пустой список и перепроверить роли после конфликта', async ({ page }) => {
  await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  await expect(page.getByLabel('Роль · Дима')).toBeVisible();
  const people = [{ memberId: south.memberId, displayName: 'Дима', role: 'ADMIN', version: 1 }];
  let attempts = 0;
  await page.route('**/teams/' + south.teamId + '/members', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { items: people } });
    attempts++;
    people[1].version++;
    people.push({ memberId: 'p', displayName: 'Пётр', role: 'PLAYER', version: 1 });
    return route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT' } });
  });
  await dialog(page).getByRole('button', { name: 'Назначить капитанов' }).tap();
  await expect(dialog(page)).toContainText('Пока нет участников');
  people.push({ memberId: 'j', displayName: 'Юля', role: 'PLAYER', version: 1 });
  await button(page, 'Обновить список').tap();
  await page.getByRole('checkbox', { name: 'Юля' }).check();
  await button(page, 'Проверить изменения · 1').tap();
  await button(page, 'Подтвердить').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Список изменился');
  await expect(dialog(page)).toContainText('Выбрано 0 из 2');
  await expect(button(page, 'Проверить изменения')).toBeDisabled();
  await expect(button(page, 'Подтвердить')).toHaveCount(0);
  await button(page, '‹ Участники и роли').tap();
  await expect(page.getByLabel('Роль · Пётр')).toBeVisible();
  expect(attempts).toBe(1);
});

test('несохранённая роль сбрасывается, когда администратор остаётся один', async ({ page }) => {
  const { writes } = await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  const self = page.getByLabel('Роль · Дима');
  const other = page.getByLabel('Роль · Юля');
  await other.selectOption('ADMIN');
  await button(page, 'Изменить роль · Юля').tap();
  await self.selectOption('PLAYER');
  await other.selectOption('CAPTAIN');
  await button(page, 'Изменить роль · Юля').tap();
  await expect(self).toBeDisabled();
  await expect(self).toHaveValue('ADMIN');
  await other.selectOption('ADMIN');
  await button(page, 'Изменить роль · Юля').tap();
  await expect(self).toBeEnabled();
  await expect(self).toHaveValue('ADMIN');
  await expect(button(page, 'Изменить роль · Дима')).toHaveCount(0);
  expect(writes.map(w => w.path)).toEqual(Array(3).fill('members/' + detail.lineup.main[1].memberId));
});

test('одновременные игры различимы до и после частичного изменения', async ({ page }) => {
  await start(page);
  const first = detail.game;
  const second = { ...first, gameId: first.gameId.slice(0, -1) + '2',
    conditions: { ...first.conditions, venue: 'Бар', number: '6' } };
  const path = '**/api/v1/teams/' + north.teamId;
  await page.route(path + '/manage/games?*', route => route.fulfill({ json: { items: [first, second] } }));
  await page.route(path + '/games/' + second.gameId, route => route.fulfill({
    status: 409, json: { code: 'VERSION_CONFLICT' },
  }));
  await button(page, 'Настройки').tap();
  await button(page, 'Опубликованные игры').tap();
  await page.getByLabel('Скрыть цену').check();
  const labels = [/22 дек.*2026.*60 секунд.*№5.*Кафе/, /22 дек.*2026.*60 секунд.*№6.*Бар/];
  for (const name of labels) await page.getByRole('checkbox', { name }).check();
  await button(page, 'Проверить даты').tap();
  for (const name of labels) await expect(dialog(page).getByText(name)).toBeVisible();
  await fits(page);
  await button(page, 'Обновить 2 игры').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Данные изменились');
  const report = dialog(page).getByText(/^Уже обновлены/);
  await expect(report).toContainText(labels[0]);
  await expect(report).not.toContainText('Бар');
  await fits(page);
});

test('роль, последний администратор и отдельное подтверждение отключения', async ({ page }) => {
  const { writes } = await start(page);
  await page.getByLabel('Команда', { exact: true }).selectOption(south.teamId);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  await expect(dialog(page)).toContainText('Мои игры');
  await expect(page.getByLabel('Роль · Дима')).toBeDisabled();
  await page.getByLabel('Роль · Юля').selectOption('ADMIN');
  await button(page, 'Изменить роль · Юля').tap();
  await expect(page.getByLabel('Роль · Дима')).toBeEnabled();
  expect(writes[0]).toMatchObject({ team: south.teamId, method: 'PATCH',
    path: 'members/' + detail.lineup.main[1].memberId, body: { expectedVersion: 4, role: 'ADMIN' } });
  await button(page, '‹ Настройки').tap();
  await button(page, 'Отключить чат').tap();
  await expect(dialog(page)).toContainText('Отключить «Мосты»?');
  await button(page, 'Оставить подключённым').tap();
  await button(page, 'Отключить чат').tap();
  expect(writes).toHaveLength(1);
  await button(page, 'Подтвердить отключение').tap();
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.getByLabel('Команда', { exact: true }).locator('option')).toHaveCount(2);
  expect(writes[1].team).toBe(south.teamId);
  expect(writes[1].body).toEqual({ expectedVersion: 3, disconnect: true });
});

test('капитан видит роли без редактора, при 403 скрываются данные команды', async ({ page }) => {
  await start(page);
  await button(page, 'Настройки').tap();
  await button(page, 'Участники и роли').tap();
  await expect(dialog(page)).toContainText('Юля');
  await expect(dialog(page).getByRole('combobox')).toHaveCount(0);
  await button(page, '‹ Настройки').tap();
  await button(page, 'Команда и игры').tap();
  await page.getByLabel('Город').fill('Омск');
  await page.route('**/settings', route => route.fulfill({ status: 403, json: { code: 'FORBIDDEN' } }));
  await button(page, 'Сохранить настройки').tap();
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  await expect(dialog(page)).toHaveCount(0);
  await expect(button(page, 'Настройки')).toHaveCount(0);
});

test('после ошибки в опубликованной игре список обновляется, повтор требует нового выбора', async ({ page }) => {
  await start(page);
  await page.emulateMedia({ colorScheme: 'dark' });
  await button(page, 'Настройки').tap();
  await button(page, 'Опубликованные игры').tap();
  await page.getByLabel(/Минимум для брони/).check();
  await page.getByLabel(/60 секунд/).check();
  await button(page, 'Проверить даты').tap();
  await expect(dialog(page).getByText('Затронутые даты')).toBeInViewport();
  await fits(page);
  await page.route('**/games/' + detail.game.gameId, route => route.fulfill({
    status: 422, json: { code: 'VALIDATION_ERROR', message: 'Минимум превышает число подтверждённых мест' },
  }), { times: 1 });
  await button(page, 'Обновить 1 игру').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Минимум превышает');
  await expect(button(page, 'Проверить даты')).toBeDisabled();
  await page.getByLabel(/Скрыть цену/).check();
  await page.getByLabel(/60 секунд/).check();
  await button(page, 'Проверить даты').tap();
  await button(page, 'Обновить 1 игру').tap();
  await expect(dialog(page)).toContainText('Обновлено игр — 1');
});

test('409 загружает новую версию без автоматической перезаписи', async ({ page }) => {
  const { writes, configs } = await start(page);
  await button(page, 'Настройки').tap();
  await button(page, 'Команда и игры').tap();
  await page.getByLabel('Город').fill('Омск');
  await page.route('**/settings', route => {
    Object.assign(configs.get(north.teamId)!, { city: 'Коломна', version: 8 });
    return route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT' } });
  }, { times: 1 });
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Данные изменились');
  await expect(page.getByLabel('Город')).toHaveValue('Коломна');
  expect(writes).toHaveLength(0);
  await page.getByLabel('Город').fill('Томск');
  await button(page, 'Сохранить настройки').tap();
  await expect(dialog(page)).toContainText('Настройки сохранены');
  expect(writes[0].body).toMatchObject({ expectedVersion: 8 });
});

test('новый шаблон и правка существующего используют собственную версию и полный набор полей', async ({ page }) => {
  const { writes } = await start(page);
  await button(page, 'Настройки').tap();
  await button(page, 'Шаблоны').tap();
  await page.getByLabel('Организатор', { exact: true }).fill('Клуб');
  await page.getByLabel('Серия', { exact: true }).fill('Лето');
  await page.getByLabel('Добавить в избранное').check();
  await page.getByLabel('Лимит мест').fill('7');
  await button(page, 'Сохранить шаблон').tap();
  await expect(dialog(page)).toContainText('Шаблон «Лето» сохранён');
  const template = { organizer: 'Клуб', series: 'Лето', favorite: true, league: null,
    captainId: null, defaults: { ...defaults, capacity: 7 } };
  expect(writes[0].method).toBe('PUT');
  expect(writes[0].body).toEqual({ ...template, expectedVersion: 0 });
  await page.route('**/templates?includeHistory=true', route => route.fulfill({ json: { items: [
    { ...template, key: 'club/1', version: 6 },
  ], history: [
    { organizer: 'Клуб', series: 'Весна', league: 'Кубок клуба' },
    { organizer: '60 секунд', series: 'Турнир', league: 'Киберлига' },
  ] } }));
  await button(page, 'Шаблоны').tap();
  await page.getByLabel('Шаблон серии').selectOption('club/1');
  await expect(page.getByLabel('Лимит мест')).toHaveValue('7');
  await page.getByLabel('Капитан игры').selectOption(north.memberId);
  const series = page.getByRole('combobox', { name: 'Серия', exact: true });
  await expect(series).toHaveValue('Лето');
  await button(page, 'Варианты · Серия').tap();
  await expect(page.getByRole('listbox').getByRole('option')).toHaveText(['Лето', 'Весна']);
  await page.getByRole('listbox').getByRole('option', { name: 'Весна' }).tap();
  await button(page, 'Варианты · Организатор').tap();
  await page.getByRole('option', { name: '60 секунд', exact: true }).tap();
  await expect(series).toHaveValue('');
  await button(page, 'Варианты · Серия').tap();
  await page.getByRole('listbox').getByRole('option', { name: 'Турнир' }).tap();
  const league = page.getByRole('combobox', { name: 'Лига', exact: true });
  await league.fill('кибер');
  await league.press('ArrowDown');
  await league.press('Enter');
  await expect(league).toHaveValue('Киберлига');
  await button(page, 'Сохранить шаблон').tap();
  await expect(dialog(page)).toContainText('Шаблон «Турнир» сохранён');
  expect(writes[1].path).toBe('templates/club%2F1');
  expect(writes[1].body).toEqual({ ...template, organizer: '60 секунд', series: 'Турнир',
    league: 'Киберлига', captainId: north.memberId, expectedVersion: 6 });
});

test('выбранные поля и даты подтверждаются отдельно, конфликт останавливает серию', async ({ page }) => {
  const { writes } = await start(page);
  const first = detail.game;
  const second = { ...first, gameId: first.gameId.slice(0, -1) + '2', version: 11,
    conditions: { ...first.conditions, title: 'Кубок', startsAt: '2026-12-24T17:00:00Z' } };
  const path = '/api/v1/teams/' + north.teamId;
  await page.route('**' + path + '/manage/games?*', route => route.fulfill({ json: { items: [
    first, second, { ...first, teamId: south.teamId, conditions: { ...first.conditions, title: 'Чужая' } },
  ] } }));
  let attempts = 0;
  await page.route('**' + path + '/games/' + second.gameId, route => {
    attempts++;
    expect(route.request().postDataJSON()).toEqual({
      confirmedStartsAt: second.conditions.startsAt, expectedVersion: 11,
      fields: { showPrice: false, bookingDeadlineAt: '2026-12-24T15:30:00.000Z' },
    });
    second.conditions.startsAt = '2026-12-25T18:00:00Z';
    return route.fulfill({ status: 409, json: { code: 'VERSION_CONFLICT' } });
  });
  await button(page, 'Настройки').tap();
  await button(page, 'Опубликованные игры').tap();
  await page.getByLabel('Скрыть цену').check();
  await page.getByLabel(/Срок заявки/).check();
  await expect(dialog(page)).not.toContainText('Чужая');
  await page.getByLabel(/60 секунд/).check();
  await page.getByLabel(/Кубок/).check();
  await button(page, 'Проверить даты').tap();
  await expect(dialog(page)).toContainText('Затронутые даты');
  await expect(dialog(page)).toContainText('22 дек.');
  await expect(dialog(page)).toContainText('24 дек.');
  expect(writes).toHaveLength(0);
  await button(page, 'Обновить 2 игры').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Данные изменились');
  await expect(dialog(page)).toContainText(/Уже обновлены.*60 секунд/);
  await expect(dialog(page)).toContainText('25 дек.');
  await expect(button(page, 'Проверить даты')).toBeDisabled();
  expect(attempts).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].path).toBe('games/' + first.gameId);
  expect(writes[0].body).toEqual({ confirmedStartsAt: first.conditions.startsAt, expectedVersion: first.version,
    fields: { showPrice: false, bookingDeadlineAt: '2026-12-22T15:00:00.000Z' } });
});

test('статус прежнего общего сообщения не управляет настройками', async ({ page }) => {
  const { configs, writes } = await start(page);
  Object.assign(configs.get(north.teamId)!.pin, { status: 'UNKNOWN', review: { jobId: crypto.randomUUID(), attempt: 2 } });
  await button(page, 'Настройки').tap();
  await expect(button(page, 'Команда и игры')).toBeVisible();
  await expect(dialog(page)).not.toContainText(/закреп|Проверить доставку|Номер найденного сообщения/i);
  expect(writes).toHaveLength(0);
});

test('потеря прав при обновлении профиля закрывает открытые настройки', async ({ page }) => {
  const { profile } = await start(page);
  await button(page, 'Настройки').tap();
  await button(page, 'Команда и игры').tap();
  await expect(page.getByLabel('Город')).toHaveValue('Москва');
  profile.teams = [{ ...north, role: 'PLAYER', canManageTeam: false }];
  await page.evaluate(() => {
    window.dispatchEvent(new Event('blur'));
    window.dispatchEvent(new Event('focus'));
  });
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.getByText('Игрок', { exact: true })).toBeVisible();
  await expect(button(page, 'Настройки')).toHaveCount(0);
});
