import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
import { test as live, dima, north, bridges, petya, yulia } from './backend';
import { login, membership, openApp, publish, setup as setupTeam, week } from './week';
import { callbackUpdate } from '../../tools/telegram-probe/scenario.mjs';
import { localTime } from '../src/captain/time';
import example from '../../contracts/examples/game.json' with { type: 'json' };
import tasks from '../../contracts/examples/tasks.json' with { type: 'json' };
import published from '../../contracts/examples/published.json' with { type: 'json' };

const team = me.teams[0];
const root = '/api/v1/teams/' + team.teamId;
const path = '/games/' + example.game.gameId;
const dialog = (page: Page) => page.getByRole('dialog');
const button = (page: Page, name: string | RegExp) => dialog(page).getByRole('button', { name, exact: typeof name === 'string' });

async function setup(page: Page) {
  await page.clock.setFixedTime(new Date('2026-12-21T14:00:00Z'));
  await mockTelegram(page);
  const detail = structuredClone(example) as Schema['GameDetail'];
  const { game } = detail;
  const lineup = detail.lineup!;
  const management = detail.management!;
  const players = [...lineup.main.slice(1), ...lineup.waitlist, ...['Рома', 'Ева', 'Ира'].map((displayName, i) => ({
    displayName, registrationId: '00000000-0000-4000-8000-00000000008' + i,
    memberId: '00000000-0000-4000-8000-00000000009' + i,
  }))];
  const members = [game.captain!, ...players.flatMap(p => p.memberId ? [{ memberId: p.memberId, displayName: p.displayName }] : [])];
  game.myRegistration = null;
  game.bookingStatus = 'NOT_REQUESTED';
  game.confirmedSeats = null;
  game.actions = { ...game.actions, canJoin: true, canLeave: false, warnBeforeLeave: false };
  management.bookingDeadlineAt = tasks.items[1].dueAt;
  management.bookingUpdatedAt = management.bookingUpdatedBy = null;
  lineup.main = players.slice(0, 4);
  lineup.waitlist = [];
  game.roster = { mainCount: 4, capacity: 8, waitingCount: 0, availableSeats: 4, canWaitlist: false };
  const task = { ...tasks.items[1], gameId: game.gameId } as Schema['Task'];
  const items = [task];
  const reads: string[] = [];
  function availability() {
    const open = game.bookingStatus !== 'DECLINED';
    const free = game.roster.capacity - lineup.main.length - lineup.waitlist.length;
    game.roster.availableSeats = open ? Math.max(0, free) : 0;
    game.roster.canWaitlist = open && free <= 0 && game.waitlistEnabled;
    game.actions.canJoin = game.roster.availableSeats > 0 || game.roster.canWaitlist;
  }
  function counts() {
    game.roster.mainCount = lineup.main.length;
    game.roster.waitingCount = lineup.waitlist.length;
    game.rosterVersion++;
    availability();
  }
  function fill(main: number, waiting = 0, capacity = 8) {
    management.capacity = game.roster.capacity = capacity;
    lineup.main = players.slice(0, main);
    lineup.waitlist = players.slice(main, main + waiting);
    counts();
  }
  function registration(registrationId: string, status: 'MAIN' | 'LEFT') {
    counts();
    return { teamId: team.teamId, gameId: game.gameId, registration: { registrationId, status, position: null },
      roster: game.roster, rosterVersion: game.rosterVersion, bookingStatus: game.bookingStatus,
      message: status === 'MAIN' ? 'В составе' : 'Запись снята' };
  }
  const writes: { method: string; path: string; body: unknown; key: string }[] = [];
  await page.route('**/api/v1/me/games', route => route.fulfill({ json: { items: [], nextCursor: null } }));
  await page.route('**/api/v1/games*', route => route.fulfill({ json: { items: [game], nextCursor: null } }));
  await page.route('**' + root + '/**', async route => {
    const req = route.request();
    const url = new URL(req.url());
    const endpoint = url.pathname.slice(root.length);
    const method = req.method();
    const ok = (json: unknown, status = 200) => route.fulfill({ json, status });
    if (method === 'GET') reads.push(endpoint + url.search);
    else {
      expect(req.headers()['x-csrf-token']).toBe(csrfToken);
      const key = req.headers()['idempotency-key'];
      expect(key).toBeTruthy();
      writes.push({ path: endpoint + url.search, method, key, body: req.postDataJSON() });
    }
    switch (endpoint) {
      case '/settings': return ok({
        city: 'Санкт-Петербург', timeZone: team.timeZone, providers: [], favoriteOrganizers: [],
        favoriteLeagues: [], version: 1, pin: published.pin,
        defaults: { minToBook: 4, capacity: 8, waitlistEnabled: true, deadlineMinutesBeforeStart: 60,
          reminders: management.reminders, showPrice: true, showAddress: true },
      });
      case '/manage/games': return ok({ items: [game] });
      case '/publications': return ok({ items: [{ ...published, gameIds: [game.gameId] }] });
      case '/tasks': return ok({ items });
      case '/members': return ok({ items: members });
      case path + '/seat-offers': return ok({ items: [] });
      case path: {
        if (method === 'PATCH') {
          const { fields } = req.postDataJSON();
          game.version++;
          if (fields.captainId) {
            game.captain = members.find(m => m.memberId === fields.captainId)!;
            game.actions.canManage = game.actions.canCancel = game.actions.canRemind = false;
            detail.management = null;
            task.assigneeId = fields.captainId;
          }
          if (fields.capacity === 8) fill(8, 1);
        }
        return ok(detail);
      }
      case path + '/cancel': return ok({ ...detail, game: { ...game, status: 'CANCELLED' } });
      case path + '/reminders': return ok({ acceptedAt: '2026-12-21T14:00:00Z' }, 202);
      case path + '/registrations': {
        const { guestName, memberId } = req.postDataJSON();
        const player = memberId ? players.find(p => p.memberId === memberId)! :
          { displayName: guestName, memberId: null, registrationId: '00000000-0000-4000-8000-000000000077' };
        lineup.main.push(player);
        return ok(registration(player.registrationId, 'MAIN'));
      }
      case path + '/booking': {
        const { status, confirmedSeats } = req.postDataJSON();
        game.bookingStatus = status;
        game.confirmedSeats = confirmedSeats;
        game.roster.capacity = confirmedSeats ?? management.capacity;
        if (status === 'REQUESTED' && lineup.waitlist.length) {
          lineup.main.push(lineup.waitlist.shift()!);
          counts();
        }
        availability();
        game.version++;
        management.bookingUpdatedBy = game.captain;
        management.bookingUpdatedAt = '2026-12-21T14:00:00Z';
        items.length = 0;
        return ok(detail);
      }
      default: {
        if (method === 'DELETE' && endpoint.startsWith(path + '/registrations/')) {
          const id = endpoint.split('/').at(-1)!;
          lineup.main = lineup.main.filter(p => p.registrationId !== id);
          return ok(registration(id, 'LEFT'));
        }
        return route.abort();
      }
    }
  });
  return { detail, game, lineup, management, items, task, writes, members, players, fill, reads };
}

async function open(page: Page) {
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await page.getByRole('button', { name: 'Управление', exact: true }).tap();
  await expect(button(page, '＋ Игра')).toBeEnabled();
}

test('на коротком экране администратор может выбрать игру без прокрутки', async ({ page }) => {
  await page.setViewportSize({ width: 384, height: 590 });
  const { game, writes } = await setup(page);
  const admin = { ...team, role: 'ADMIN', canChangeRoles: true, canDisconnect: true };
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [admin] } }));
  game.estimate = null;
  game.conditions.price.extra = null;
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  const card = page.getByRole('article');
  const manage = card.getByRole('button', { name: 'Управлять', exact: true });
  await expect(manage).toBeInViewport({ ratio: 1 });
  await expect(card.getByRole('button', { name: 'Записаться' })).toBeInViewport({ ratio: 1 });
  await expect(page.getByRole('button', { name: 'Назначить капитанов' })).toBeHidden();
  await expect(page.getByRole('button', { name: 'Фильтры' })).toHaveAttribute('aria-expanded', 'false');
  await manage.tap();
  await expect(dialog(page)).toContainText('Заявка не подана');
  await button(page, '‹ К карточке игры').tap();
  await expect(page.getByRole('button', { name: 'К расписанию' })).toBeVisible();
  expect(writes).toEqual([]);
});

test('карточки раскрываются по одной и не сбрасывают выбор черновиков', async ({ page }) => {
  await page.setViewportSize({ width: 384, height: 590 });
  const { detail, game, writes } = await setup(page);
  const second = structuredClone(game);
  second.gameId = crypto.randomUUID();
  second.conditions.title = 'Музыкальный квиз';
  second.conditions.startsAt = '2026-12-23T16:30:00Z';
  const draft = structuredClone(game);
  draft.gameId = crypto.randomUUID();
  draft.status = 'DRAFT';
  draft.conditions.title = 'Кинопремьеры';
  draft.conditions.startsAt = '2026-12-24T16:30:00Z';
  await page.route('**' + root + '/manage/games*', route => route.fulfill({ json: { items: [draft, second, game] } }));
  await page.route('**' + root + '/games/' + second.gameId, route => route.fulfill({ json: { ...detail, game: second } }));
  await open(page);
  const cards = dialog(page).getByRole('article');
  await expect(cards.nth(1)).toBeInViewport({ ratio: 1 });
  const choice = dialog(page).getByRole('checkbox', { name: /Кинопремьеры/ });
  await choice.check();
  await expect(button(page, 'Состав')).toHaveCount(0);
  await button(page, /60 секунд №/).tap();
  await button(page, 'Состав').tap();
  await expect(cards.first()).toContainText('Основной состав');
  await button(page, /Музыкальный квиз/).tap();
  await expect(cards.first()).not.toContainText('Основной состав');
  await expect(cards.nth(1)).toContainText('Заявка не подана');
  await button(page, 'Условия').tap();
  await expect(cards.nth(1)).toContainText(second.conditions.address!);
  await button(page, /Кинопремьеры/).tap();
  await expect(button(page, 'Условия')).toHaveCount(0);
  await expect(choice).toBeChecked();
  await button(page, /Кинопремьеры/).tap();
  await expect(button(page, 'Изменить')).toHaveCount(0);
  await expect(button(page, 'Предпросмотр · 1')).toBeEnabled();
  expect(writes).toEqual([]);
});

test('на коротком экране раскрытые действия доступны сразу', async ({ page }) => {
  await page.setViewportSize({ width: 384, height: 590 });
  const { writes } = await setup(page);
  await manage(page);
  await button(page, 'Ещё').tap();
  await expect(button(page, 'Отменить игру')).toBeInViewport({ ratio: 1 });
  await button(page, 'Ещё').tap();
  await button(page, 'Напомнить').tap();
  await expect(button(page, 'Подтвердить отправку')).toBeInViewport({ ratio: 1 });
  await button(page, 'Не отправлять').tap();
  await button(page, 'Состав').tap();
  await button(page, /Добавить в состав/).tap();
  await expect(button(page, 'Записать участника')).toBeInViewport({ ratio: 1 });
  expect(writes).toEqual([]);
});

test('порог достигнут без участия капитана, переход к организатору не меняет бронь', async ({ page, context }) => {
  const { task, game, writes } = await setup(page);
  await context.route('https://example.org/**', route => route.fulfill({ body: 'Организатор' }));
  await open(page);
  await expect(button(page, /Минимум для брони набран/)).toHaveCount(1);
  await expect(button(page, /Минимум для брони набран/)).toContainText('4 из 8');
  await expect(dialog(page).getByText('Минимум набран', { exact: true })).toBeVisible();
  await button(page, /Минимум для брони набран/).tap();
  await expect(dialog(page)).toContainText('4/8');
  await expect(dialog(page)).toContainText('21 дек');
  const popup = page.waitForEvent('popup');
  await dialog(page).getByRole('link', { name: /Открыть регистрацию/ }).tap();
  const external = await popup;
  await expect(external).toHaveURL(game.conditions.organizerUrl!);
  await external.close();
  expect(writes).toEqual([]);
  await button(page, 'Отметить отправку заявки').tap();
  await expect(dialog(page)).toContainText('Ждём ответ');
  expect(writes).toEqual([expect.objectContaining({ method: 'PUT', path: path + '/booking',
    body: { expectedVersion: 4, status: 'REQUESTED', confirmedSeats: null } })]);
  await dialog(page).locator('.schedule-toggle[aria-expanded=true]').tap();
  await expect(dialog(page)).not.toContainText(task.message);
});

test('при росте состава задача остаётся одна и открывает актуальную игру', async ({ page }) => {
  const { task, fill } = await setup(page);
  await open(page);
  await expect(button(page, /Минимум для брони набран/)).toBeVisible();
  fill(5);
  task.message = 'Минимум для брони набран';
  await button(page, 'Обновить расписание').tap();
  await expect(button(page, /Минимум для брони набран/)).toContainText('5 из 8');
  await expect(button(page, /Минимум для брони набран/)).toHaveCount(1);
  await button(page, /Минимум для брони набран/).tap();
  await expect(dialog(page)).toContainText('5/8');
});

async function manage(page: Page) {
  await open(page);
  await dialog(page).locator('.schedule-toggle').first().tap();
  await expect(button(page, 'Состав')).toBeVisible();
}

async function fits(page: Page) {
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
}

test('седьмой игрок остаётся в составе при частичной брони, капитан расширяет бронь явно', async ({ page }) => {
  const { fill, writes } = await setup(page);
  fill(7);
  await manage(page);
  await button(page, 'Подтвердить бронь').tap();
  await dialog(page).getByLabel('Подтверждено мест').fill('6');
  await expect(dialog(page)).not.toContainText('набор приостановится');
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page)).toContainText('7/6');
  await expect(dialog(page)).not.toContainText('согласуйте снятие');
  await fits(page);
  await button(page, 'Состав').tap();
  await expect(button(page, /^Снять /)).toHaveCount(7);
  await expect(dialog(page)).toContainText('Добавить в резерв');
  await button(page, /Добавить в резерв/).tap();
  await expect(button(page, 'Записать участника')).toBeVisible();
  await button(page, 'Бронь').tap();
  await button(page, 'Изменить число мест').tap();
  await dialog(page).getByLabel('Подтверждено мест').fill('8');
  await button(page, 'Обновить бронь').tap();
  await expect(dialog(page)).toContainText('7/8');
  expect(writes.map(r => r.body)).toEqual([6, 8].map((confirmedSeats, i) =>
    ({ confirmedSeats, expectedVersion: 4 + i, status: 'CONFIRMED' })));
});

test('частичная бронь ограничивает набор, недобор после подтверждения сохраняет бронь', async ({ page }) => {
  const { game, fill, management, items, task, writes } = await setup(page);
  fill(6, 1, 6);
  management.capacity = 8;
  game.bookingStatus = 'CONFIRMED';
  game.confirmedSeats = 6;
  items.length = 0;
  await manage(page);
  await expect(dialog(page)).toContainText('6/6');
  await expect(dialog(page)).toContainText('Лимит 8');
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('1. Рома');
  await expect(dialog(page)).toContainText('Добавить в резерв');
  fill(3, 0, 6);
  management.capacity = 8;
  items.push({ ...task, kind: 'LOW_ROSTER', message: 'Проверьте бронь' });
  await dialog(page).locator('.schedule-toggle[aria-expanded=true]').tap();
  await button(page, 'Обновить расписание').tap();
  await button(page, /Проверьте бронь/).tap();
  await expect(dialog(page)).toContainText('3/6');
  await expect(dialog(page)).toContainText('Проверьте число мест');
  await expect(dialog(page)).toContainText('Бронь подтверждена');
  expect(writes).toEqual([]);
});

test('срочный срок при недоборе, подтверждение ниже минимума только с согласием', async ({ page }) => {
  const { game, task, management, fill, writes } = await setup(page);
  fill(3);
  game.bookingAtRisk = true;
  task.kind = 'BOOKING_DEADLINE';
  task.message = 'Срок подачи заявки истёк';
  task.dueAt = management.bookingDeadlineAt = '2026-12-21T13:00:00Z';
  await open(page);
  const urgent = button(page, /Срочно.*Срок подачи/);
  await expect(urgent).toContainText('16:00');
  await urgent.tap();
  await expect(dialog(page)).toContainText('Бронь под вопросом');
  await expect(dialog(page)).toContainText('До минимума не хватает 1');
  await button(page, 'Подтвердить бронь').tap();
  await dialog(page).getByLabel('Подтверждено мест').fill('3');
  await expect(button(page, 'Бронь подтверждена')).toBeDisabled();
  expect(writes).toEqual([]);
  await dialog(page).getByLabel(/Согласен на состав/).check();
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page)).toContainText('3/3');
  await expect(dialog(page)).not.toContainText('До минимума не хватает');
  await expect(dialog(page)).not.toContainText('Проверьте число мест');
  expect(writes[0].body).toEqual({ expectedVersion: 4, confirmedSeats: 3, status: 'CONFIRMED', acceptBelowMinimum: true });
});

test('отказ сохраняет резерв после снятия игрока до повторной заявки', async ({ page }) => {
  const { fill, players, writes } = await setup(page);
  fill(6, 1, 6);
  await manage(page);
  await button(page, 'Отметить отказ').tap();
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить отказ').tap();
  await expect(dialog(page)).toContainText('В брони отказано');
  await button(page, 'Состав').tap();
  await button(page, 'Снять Юля').tap();
  await expect(button(page, 'Подтвердить снятие')).toBeDisabled();
  await dialog(page).getByLabel('Причина снятия').selectOption('BY_REQUEST');
  await button(page, 'Подтвердить снятие').tap();
  await expect(dialog(page)).toContainText('5/6');
  await expect(dialog(page)).toContainText('1. Рома');
  await expect(button(page, 'Записать участника')).toHaveCount(0);
  expect(writes[1]).toMatchObject({ method: 'DELETE', path: path + '/registrations/' + players[0].registrationId + '?reason=BY_REQUEST' });
  await button(page, 'Бронь').tap();
  await button(page, 'Повторная заявка отправлена').tap();
  await expect(dialog(page)).toContainText('Ждём ответ');
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('6. Рома');
  await expect(dialog(page)).toContainText('Резерв пуст');
  expect(writes.map(r => r.body)).toEqual([{ expectedVersion: 4, confirmedSeats: null, status: 'DECLINED' },
    null, { expectedVersion: 5, confirmedSeats: null, status: 'REQUESTED' }]);
});

test('резерв нельзя скрыть, после роста лимита с 6 до 8 виден новый порядок', async ({ page }) => {
  const { fill, writes, game } = await setup(page);
  fill(6, 3, 6);
  await manage(page);
  await button(page, 'Условия').tap();
  await button(page, 'Условия, лимиты и капитан').tap();
  const reserve = dialog(page).getByLabel('Вести резерв');
  await reserve.uncheck();
  await button(page, 'Проверить изменения').tap();
  await expect(dialog(page)).toContainText('В резерве есть игроки');
  expect(writes).toEqual([]);
  await reserve.check();
  await dialog(page).getByLabel('Лимит', { exact: true }).fill('8');
  await button(page, 'Проверить изменения').tap();
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page)).toContainText('8/8');
  expect(writes[0]).toMatchObject({ method: 'PATCH', path, body: {
    expectedVersion: 4, confirmedStartsAt: game.conditions.startsAt, fields: { capacity: 8 },
  } });
  await dialog(page).locator('.schedule-toggle').first().tap();
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('7. Рома');
  await expect(dialog(page)).toContainText('8. Ева');
  await expect(dialog(page)).toContainText('1. Ира');
});

test('участник, легионер с пригласившим и подтверждение внепланового напоминания', async ({ page }) => {
  const { players, writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  await button(page, /Добавить в состав/).tap();
  await dialog(page).getByLabel('Участник команды').selectOption(players[4].memberId!);
  await button(page, 'Записать участника').tap();
  await expect(dialog(page)).toContainText('5. Оля');
  await button(page, /Добавить в состав/).tap();
  await button(page, 'Легионер').tap();
  await dialog(page).getByLabel('Имя легионера').fill(' Никита ');
  await dialog(page).getByLabel('Кто пригласил').selectOption(players[0].memberId!);
  await fits(page);
  await button(page, 'Записать легионера').tap();
  await expect(dialog(page)).toContainText('6. Никита · легионер');
  expect(writes.map(r => r.body)).toEqual([{ memberId: players[4].memberId },
    { guestName: 'Никита', invitedBy: players[0].memberId }]);
  await button(page, 'Напомнить').tap();
  await expect(dialog(page)).toContainText('чат «Север»');
  await button(page, 'Не отправлять').tap();
  expect(writes).toHaveLength(2);
  await button(page, 'Напомнить').tap();
  await button(page, 'Подтвердить отправку').tap();
  await expect(dialog(page)).toContainText('Напоминание в очереди. Бот уточнит условия и состав перед отправкой.');
  await expect(dialog(page)).toContainText('площадка отказала, напоминание не уйдёт');
  await fits(page);
  expect(writes[2]).toMatchObject({ method: 'POST', path: path + '/reminders' });
  expect(new Set(writes.map(w => w.key)).size).toBe(3);
});

test('обновление участников исключает выбывшего игрока и пригласившего', async ({ page }) => {
  const { members, players, writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  const id = players[4].memberId!;
  await button(page, /Добавить в состав/).tap();
  await dialog(page).getByLabel('Участник команды').selectOption(id);
  await button(page, 'Легионер').tap();
  await dialog(page).getByLabel('Имя легионера').fill('Никита');
  await dialog(page).getByLabel('Кто пригласил').selectOption(id);
  members.splice(members.findIndex(m => m.memberId === id), 1);
  await button(page, 'Ещё').tap();
  await button(page, 'Обновить игру').tap();
  await expect(dialog(page).getByLabel('Кто пригласил')).toHaveValue('');
  await button(page, 'Участник').tap();
  await expect(dialog(page).getByLabel('Участник команды')).toHaveValue('');
  await expect(button(page, 'Записать участника')).toBeDisabled();
  await button(page, 'Легионер').tap();
  await button(page, 'Записать легионера').tap();
  await expect(dialog(page)).toContainText('Никита · легионер');
  expect(writes.map(w => w.body)).toEqual([{ guestName: 'Никита' }]);
});

async function assignedCaptain(page: Page) {
  const state = await setup(page);
  const { task, game, items } = state;
  const assigned = { ...team, role: 'PLAYER', canManageTeam: false };
  const other = { ...game, gameId: tasks.items[1].gameId!, captain: state.players[0],
    conditions: { ...game.conditions, title: 'Другая игра' },
    actions: { ...game.actions, canManage: false, canRemind: false, canCancel: false } };
  items.push({ ...task, taskId: tasks.items[0].taskId, gameId: other.gameId, message: 'Чужая задача' });
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [assigned] } }));
  await page.route('**/api/v1/games*', route => route.fulfill({ json: { items: [game, other], nextCursor: null } }));
  await page.route('**' + root + '/games/' + other.gameId, route => route.fulfill({ json: {
    ...state.detail, game: other, management: null,
  } }));
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await expect(page.getByRole('button', { name: /Минимум для брони набран/ })).toBeVisible();
  await expect(page.getByText('Чужая задача')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Управление', exact: true })).toHaveCount(0);
  return state;
}

test('после старта назначенный капитан может только подтвердить отмену игры', async ({ page }) => {
  const { game, writes } = await assignedCaptain(page);
  game.conditions.startsAt = '2026-12-21T13:00:00Z';
  game.conditions.endsAt = '2026-12-21T16:00:00Z';
  game.actions.canRemind = game.actions.canJoin = false;
  await page.getByRole('button', { name: game.conditions.title, exact: true }).tap();
  await page.getByRole('button', { name: 'Управлять игрой' }).tap();
  await expect(dialog(page)).toContainText('Отменить «' + game.conditions.title);
  await expect(button(page, 'Состав')).toHaveCount(0);
  await expect(button(page, 'Условия, лимиты и капитан')).toHaveCount(0);
  await expect(button(page, 'Подтвердить отмену')).toBeEnabled();
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить отмену').tap();
  await expect(dialog(page)).toHaveCount(0);
  expect(writes).toMatchObject([{ method: 'POST', path: path + '/cancel',
    body: { expectedVersion: game.version, reason: null } }]);
});

test('назначение на одну игру и передача без прав на команду', async ({ page }) => {
  const { reads, game, players, writes, detail, management } = await assignedCaptain(page);
  await page.getByRole('button', { name: 'Другая игра', exact: true }).tap();
  await expect(page.getByRole('link', { name: /Маршрут/ })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Управлять игрой' })).toHaveCount(0);
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await page.getByRole('button', { name: /Минимум для брони набран/ }).tap();
  await button(page, 'Условия, лимиты и капитан').tap();
  await dialog(page).getByLabel('Капитан', { exact: true }).selectOption(players[0].memberId!);
  await button(page, 'Проверить изменения').tap();
  await expect(dialog(page)).toContainText('Капитан · Юля');
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.getByText('Капитан · Юля')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Управлять игрой' })).toHaveCount(0);
  expect(reads).toContain('/members?gameId=' + game.gameId);
  expect(reads.some(url => /^\/(settings|templates|manage|members$)/.test(url))).toBe(false);
  expect(writes.map(w => w.body)).toEqual([{ fields: { captainId: players[0].memberId }, expectedVersion: 4,
    confirmedStartsAt: game.conditions.startsAt }]);
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(page.getByRole('heading', { name: /Требует внимания/ })).toHaveCount(0);

  // Open the same schedule with the new captain's contract responses.
  await page.route('**/api/v1/me', route => route.fulfill({ json: {
    ...me, userId: '00000000-0000-4000-8000-000000000004', name: 'Юля',
    teams: [{ ...team, ...game.captain, role: 'PLAYER', canManageTeam: false }],
  } }));
  game.actions.canManage = true;
  detail.management = management;
  await page.reload();
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await page.getByRole('button', { name: /Минимум для брони набран/ }).tap();
  await expect(dialog(page)).toContainText('Капитан · Юля');
  await expect(button(page, 'Напомнить об игре')).toHaveCount(0);
});

test('смена капитана между открытием формы и подтверждением блокирует отправку', async ({ page }) => {
  const { game, writes, detail } = await assignedCaptain(page);
  await page.getByRole('button', { name: /Минимум для брони набран/ }).tap();
  await button(page, 'Напомнить об игре').tap();
  game.actions.canManage = game.actions.canRemind = false;
  detail.management = null;
  await button(page, 'Подтвердить отправку').tap();
  await expect(page.getByText(/Нет доступа/)).toBeVisible();
  expect(writes).toEqual([]);
});

test('перед действием капитан видит изменившийся состав без записи по устаревшей форме', async ({ page }) => {
  const { fill, writes } = await setup(page);
  await manage(page);
  await button(page, 'Подтвердить бронь').tap();
  await dialog(page).getByLabel('Подтверждено мест').fill('6');
  fill(7);
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('состав изменились');
  await expect(dialog(page)).toContainText('7/8');
  expect(writes).toEqual([]);
});

test('после успешной записи и ошибки чтения повтор обновляет только состав', async ({ page }) => {
  const { writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  await button(page, /Добавить в состав/).tap();
  await button(page, 'Легионер').tap();
  await dialog(page).getByLabel('Имя легионера').fill('Маша');
  await page.route('**' + root + path, route => writes.length === 1 ? route.abort() : route.fallback(), { times: 2 });
  await button(page, 'Записать легионера').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Не удалось обновить игру');
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('5. Маша · легионер');
  expect(writes.map(r => r.body)).toEqual([{ guestName: 'Маша' }]);
});

const pendingSeats = (page: Page) => dialog(page).getByRole('region', { name: /Ожидают ответа/ });
const passSeat = (page: Page, name: string) => pendingSeats(page).getByRole('button', { name: 'Передать место · ' + name });

test.describe('Удержанные места', () => {
  test('ответ на приглашение между чтением и передачей обновляет экран без повторной команды', async ({ page }) => {
    const { game, lineup, fill } = await setup(page);
    fill(4, 3, 5);
    const [player] = lineup.waitlist;
    const offer: Schema['SeatOffer'] = {
      offerId: '00000000-0000-4000-8000-000000000137', registrationId: player.registrationId,
      offeredAt: '2026-12-21T14:00:00Z', guestName: null, responsibleId: player.memberId,
      responsibleName: player.displayName, canRespond: false, canAccept: false, canPass: true,
    };
    let active = true;
    await page.route('**' + root + path + '/seat-offers', route => route.fulfill({ json: { items: active ? [offer] : [] } }));
    const attempts: string[] = [];
    await page.route('**' + root + path + '/seat-offers/' + offer.offerId + '/pass', route => {
      const request = route.request();
      expect(request.method()).toBe('POST');
      expect(request.postData()).toBeNull();
      expect(request.headers()['x-csrf-token']).toBe(csrfToken);
      attempts.push(request.headers()['idempotency-key']);
      active = false;
      lineup.main.push(lineup.waitlist.shift()!);
      game.roster = { mainCount: 5, capacity: 5, waitingCount: 2, availableSeats: 0, canWaitlist: true };
      game.rosterVersion++;
      return route.fulfill({ status: 409, json: { code: 'STALE_OFFER' } });
    });
    await manage(page);
    await button(page, 'Состав').tap();
    await expect(pendingSeats(page)).toContainText(player.displayName);
    await passSeat(page, player.displayName).tap();
    await button(page, 'Подтвердить передачу').tap();
    await expect(dialog(page)).toContainText('Приглашение уже закрыто');
    await expect(pendingSeats(page)).toHaveCount(0);
    await expect(dialog(page).getByRole('heading', { name: 'Основной состав · 5' })).toBeVisible();
    await expect(button(page, 'Повторить запрос')).toHaveCount(0);
    expect(attempts).toEqual([expect.stringMatching(/^[\da-f-]{36}$/)]);
  });

  test('прежний капитан теряет право передать место из открытого состава', async ({ page }) => {
    const { game, detail, lineup, fill, writes } = await assignedCaptain(page);
    fill(4, 2, 5);
    const [guest, newCaptain] = lineup.waitlist;
    guest.memberId = null;
    await page.route('**' + root + path + '/seat-offers', route => route.fulfill({ json: { items: [{
      offerId: '00000000-0000-4000-8000-000000000137', registrationId: guest.registrationId,
      offeredAt: '2026-12-21T14:00:00Z', guestName: guest.displayName,
      responsibleId: game.captain?.memberId, responsibleName: game.captain?.displayName,
      canRespond: true, canAccept: true, canPass: true,
    }] } }));
    await page.getByRole('button', { name: /Минимум для брони набран/ }).tap();
    await button(page, 'Состав').tap();
    await expect(pendingSeats(page)).toContainText('За легионера отвечает ' + game.captain?.displayName);
    await passSeat(page, guest.displayName).tap();
    game.captain = { memberId: newCaptain.memberId!, displayName: newCaptain.displayName };
    game.version++;
    game.actions.canManage = game.actions.canRemind = false;
    detail.management = null;
    await button(page, 'Подтвердить передачу').tap();
    await expect(page.getByText(/Нет доступа/)).toBeVisible();
    await expect(dialog(page)).toHaveCount(0);
    expect(writes).toEqual([]);
  });
});

test('нет капитана, задача доступна администратору даже при пустом составе', async ({ page }) => {
  const { task, game, fill } = await setup(page);
  fill(0);
  game.estimate = null;
  game.captain = null;
  task.kind = 'NO_CAPTAIN';
  task.assigneeId = null;
  task.message = 'Назначьте капитана';
  await page.route('**/api/v1/me', route => route.fulfill({ json: {
    ...me, teams: [{ ...team, role: 'ADMIN', canChangeRoles: true, canDisconnect: true }],
  } }));
  await open(page);
  await button(page, /Назначьте капитана/).tap();
  await expect(dialog(page)).toContainText('Капитан · Не назначен');
  await button(page, 'Условия').tap();
  await button(page, 'Условия, лимиты и капитан').tap();
  await expect(dialog(page).getByLabel('Капитан', { exact: true })).toHaveValue('');
});

test('задачи другой команды и завершённые задачи скрыты, чужая карточка отклоняется', async ({ page }) => {
  const { items, task, writes, game, detail } = await setup(page);
  items.push({ ...task, teamId: me.teams[1].teamId, message: 'Чужая задача' }, { ...task, status: 'DONE', message: 'Готово' });
  await page.route('**' + root + path, route => route.fulfill({ json: {
    ...detail, game: { ...game, teamId: me.teams[1].teamId },
  } }));
  await open(page);
  await expect(button(page, /Минимум для брони набран/)).toBeVisible();
  await expect(dialog(page)).not.toContainText('Чужая задача');
  await expect(dialog(page)).not.toContainText('Готово');
  await button(page, /Минимум для брони набран/).tap();
  await expect(page.getByText(/Нет доступа/)).toBeVisible();
  expect(writes).toEqual([]);
});

const tap = (page: Page, name: string) => page.getByRole('button', { name, exact: true }).tap();
const gameRow = (page: Page, title: string) => dialog(page).getByRole('article').filter({ hasText: title });

live.describe('Удержанные места · API и PostgreSQL', () => {
  live.use({ ignoreHTTPSErrors: true });
  live.setTimeout(90_000);

  live('A05, A12, A21 · два легионера, ответ в чате одновременно с передачей места', async ({ backend }) => {
    const { a, b, a2, b1 } = await week(backend);
    const { bot, webhook, idle } = backend;
    const before = await b.api(b1);
    const other = bot.post(bridges.id);
    const detail = () => a.api<Schema['GameDetail']>(a2);
    const offers = async () => (await a.api<Schema['SeatOffers']>(a2 + '/seat-offers')).items;
    const { items } = await a.api<Schema['Members']>(a.path + '/members');
    const inviter = items.find(m => m.displayName === petya.first_name)!;
    const add = (data: Schema['AddRegistration']) => a.api(a2 + '/registrations', 'POST', data);
    await add({ memberId: inviter.memberId });
    await add({ guestName: 'Варя', invitedBy: inviter.memberId });
    await add({ guestName: 'Варя' });
    await add({ memberId: items.find(m => m.displayName === yulia.first_name)!.memberId });
    const { game, lineup } = await detail();
    const [invited, guest, next] = lineup!.waitlist;
    await backend.kickoff(game.gameId, 60);
    const current = await detail();
    await a.api(a2, 'PATCH', { expectedVersion: game.version, confirmedStartsAt: current.game.conditions.startsAt,
      fields: { capacity: 8 } });
    await idle();
    const held = await offers();
    expect(held).toMatchObject([
      { registrationId: invited.registrationId, responsibleId: inviter.memberId, canRespond: false },
      { registrationId: guest.registrationId, responsibleId: game.captain!.memberId, canAccept: true },
    ]);
    const [first, second] = held.map(o => bot.invitation(north.id, o.offerId));
    const answer = (id: number, index: number, user: typeof dima) => callbackUpdate(id, [first, second][index],
      user, 'a:' + held[index].offerId.replaceAll('-', ''));
    const reply = (id: number) => bot.calls.find(c => c.method === 'answerCallbackQuery' &&
      c.body.callback_query_id === String(id))?.body.text;
    expect(first.text).toContain('tg://user?id=' + petya.id);
    expect(second.text).toContain('tg://user?id=' + dima.id);
    await webhook(answer(101, 0, dima));
    await webhook(answer(102, 1, petya));
    await idle();
    for (const id of [101, 102]) expect(reply(id)).toContain('Кнопка больше не действует');
    expect(await offers()).toEqual(held);
    await webhook(answer(103, 1, dima));
    await idle();
    expect(await offers()).toEqual([held[0]]);
    const afterSecond = await detail();
    expect(afterSecond.lineup!.main.at(-1)).toEqual(guest);
    expect(afterSecond.lineup!.waitlist).toEqual([invited, next]);

    const click = answer(104, 0, petya);
    const pass = a2 + '/seat-offers/' + held[0].offerId + '/pass';
    await backend.race(game.gameId, () => Promise.all([webhook(click), a.api(pass, 'POST', undefined, [200, 409])]));
    await idle();
    const result = await detail();
    expect(result.game.rosterVersion).toBe(afterSecond.game.rosterVersion + 1);
    expect(result.lineup!.waitlist).toEqual([next]);
    const accepted = result.lineup!.main.length === 8;
    expect(reply(104)).toContain(accepted ? 'Место подтверждено' : 'Кнопка больше не действует');
    expect(result.lineup!.main).toEqual([...afterSecond.lineup!.main, ...(accepted ? [invited] : [])]);
    expect(await offers()).toMatchObject(accepted ? [] : [{ registrationId: next.registrationId }]);
    const start = bot.calls.length;
    await webhook(click);
    await webhook(answer(105, 0, petya));
    await a.api(pass, 'POST', undefined, 409);
    await idle();
    expect(reply(105)).toContain('Кнопка больше не действует');
    expect(await detail()).toEqual(result);
    expect(bot.calls.slice(start).filter(c => /^(edit|send)/.test(c.method))).toEqual([]);
    expect(bot.post(bridges.id)).toEqual(other);
    expect(await b.api(b1)).toEqual(before);
    await Promise.all([a.close(), b.close()]);
  });

  live('капитан передаёт одно место, подтверждение второго обновляет открытый состав', async ({ backend, page, browser }) => {
    const { a, b, a1 } = await week(backend);
    const { game } = await a.api<Schema['GameDetail']>(a1);
    await a.api(a1, 'PATCH', { expectedVersion: game.version, confirmedStartsAt: game.conditions.startsAt, fields: {
      startsAt: new Date(Date.now() + 3 * 3600_000).toISOString(), endsAt: null, capacity: 4,
    } });
    const { items: members } = await a.api<Schema['Members']>(a.path + '/members');
    const member = (name: string) => members.find(person => person.displayName === name)!;
    const add = (input: Schema['AddRegistration']) => a.api(a1 + '/registrations', 'POST', input);
    for (const player of north.players.slice(2, 6)) await add({ memberId: member(player.first_name).memberId });
    await add({ guestName: 'Варя', invitedBy: member(petya.first_name).memberId });
    await add({ memberId: member(yulia.first_name).memberId });
    const others = north.players.slice(6, 9);
    for (const player of others) await add({ memberId: member(player.first_name).memberId });
    const detail = () => a.api<Schema['GameDetail']>(a1);
    const before = await detail();
    const queued = before.lineup!.waitlist;
    await a.api(a1, 'PATCH', { expectedVersion: before.game.version,
      confirmedStartsAt: before.game.conditions.startsAt, fields: { capacity: 6 } });
    const offers = async () => (await a.api<Schema['SeatOffers']>(a1 + '/seat-offers')).items;
    const initial = await offers();
    expect(initial.map(o => o.registrationId)).toEqual(queued.slice(0, 2).map(p => p.registrationId));
    const [guestOffer, playerOffer] = initial;

    await page.clock.install();
    await openApp(page, backend.url, dima, a.key);
    await tap(page, 'Все игры');
    await tap(page, game.conditions.title);
    await tap(page, 'Управлять игрой');
    await button(page, 'Состав').tap();
    const pending = pendingSeats(page);
    await expect(pending.getByRole('heading')).toHaveText('Ожидают ответа · 2');
    await expect(pending).toContainText('Варя · легионер');
    await expect(pending).toContainText('За легионера отвечает Петя');
    await expect(pending).toContainText('2. Юля');
    await fits(page);

    await passSeat(page, 'Варя').tap();
    await button(page, 'Продолжить ждать').tap();
    expect(await offers()).toEqual([guestOffer, playerOffer]);
    await passSeat(page, 'Варя').tap();
    const [passed] = await Promise.all([
      page.waitForResponse(r => r.url().endsWith(a1 + '/seat-offers/' + guestOffer.offerId + '/pass')),
      button(page, 'Подтвердить передачу').tap(),
    ]);
    expect(passed.status()).toBe(200);
    expect(passed.request().postData()).toBeNull();
    expect(passed.request().headers()['idempotency-key']).toBeTruthy();
    await expect(pending).toContainText('2. ' + others[0].first_name);
    await expect(pending).toContainText('1. Юля');
    await expect(pending).not.toContainText('Варя');
    expect(await offers()).toMatchObject([playerOffer, { registrationId: queued[2].registrationId }]);
    const passedLineup = (await detail()).lineup!;
    expect(passedLineup.main).toHaveLength(4);
    expect(passedLineup.waitlist).toEqual(queued.slice(1));

    const julia = await login(backend.url, yulia, a.key);
    const answer = await julia.api<Schema['RegistrationChange']>(a1 + '/seat-offers/' + playerOffer.offerId + '/answer',
      'POST', { answer: 'ACCEPT' });
    expect(answer.registration).toEqual({ registrationId: queued[1].registrationId, status: 'MAIN', position: null });
    await page.clock.fastForward(15_000);
    const main = dialog(page).getByRole('heading', { name: 'Основной состав · 5' }).locator('..');
    await expect(main).toContainText('Юля');
    await expect(pending.getByRole('heading')).toHaveText('Ожидают ответа · 1');
    await expect(pending).toContainText('1. ' + others[0].first_name);
    const reserve = dialog(page).getByRole('heading', { name: 'Резерв · 2' }).locator('..');
    await expect(reserve.locator('.cap-row span')).toHaveText(others.slice(1).map((player, i) => `${i + 2}. ${player.first_name}`));
    expect((await detail()).lineup!.waitlist).toEqual(queued.slice(2));

    const player = await browser.newPage({ ignoreHTTPSErrors: true });
    await openApp(player, backend.url, yulia, a.key);
    await tap(player, game.conditions.title);
    await expect(player.getByRole('link', { name: /Маршрут/ })).toBeVisible();
    await expect(player.getByRole('button', { name: 'Управлять игрой' })).toHaveCount(0);
    await expect(pendingSeats(player)).toHaveCount(0);
    const [remaining] = await offers();
    await julia.api(a1 + '/seat-offers/' + remaining.offerId + '/pass', 'POST', undefined, 403);
    expect(await offers()).toEqual([remaining]);
    await Promise.all([player.close(), julia.close(), a.close(), b.close()]);
  });
});

async function openTask(page: Page, name: RegExp) {
  const tasks = dialog(page).getByRole('region', { name: 'Задачи капитана' });
  await expect(tasks).toBeVisible();
  const more = tasks.getByRole('button', { name: /Ещё задачи/ });
  if (await more.isVisible()) await more.tap();
  await tasks.getByRole('button', { name }).tap();
}

live.describe('Игровая неделя · API и PostgreSQL', () => {
  live.use({ ignoreHTTPSErrors: true });
  live.setTimeout(90_000);

  live('A09–A12, A22 · предварительная бронь, перенос и полдень по Москве', async ({ backend }) => {
    const { bot, idle, timers } = backend;
    const a = await setupTeam(backend, north, 10);
    const b = await setupTeam(backend, bridges, 20);
    const tuesday = new Date(backend.startedAt.getTime() + 3 * 3600_000);
    tuesday.setUTCDate(tuesday.getUTCDate() + 2 + (7 - tuesday.getUTCDay()) % 7);
    const date = (days: number, time: string) =>
      new Date(tuesday.getTime() + days * 86400_000).toISOString().slice(0, 10) + 'T' + time + ':00+03:00';
    const startsAt = date(0, '19:30');
    const prebooked = { capacity: 8, minToBook: 4, startsAt, bookingStatus: 'CONFIRMED', confirmedSeats: 6 } as const;
    const [b1] = await publish(b, [{ title: 'Музыка', capacity: 8, startsAt: date(4, '19:30') }]);
    const [small, full] = await publish(a, [
      { ...prebooked, title: 'Классика', reminders: { dayBefore: false, twoHoursBefore: false, localTime: null } },
      { ...prebooked, title: 'Музыка', reminders: { dayBefore: false, twoHoursBefore: false, localTime: '12:00' } },
    ]);
    await idle();
    const before = await b.api(b1);
    const other = bot.post(bridges.id);
    const original = bot.post(north.id);
    const start = bot.calls.length;
    const { items } = await a.api<Schema['Members']>(a.path + '/members');
    const add = (path: string, user: typeof dima) => a.api(path + '/registrations', 'POST',
      { memberId: items.find(m => m.displayName === user.first_name)!.memberId });
    const detail = () => a.api<Schema['GameDetail']>(full);
    const tasks = async () => (await a.api<Schema['Tasks']>(a.path + '/tasks')).items.filter(t => t.status === 'OPEN');
    for (const user of [dima, yulia, petya]) {
      await add(small, user);
      await add(full, user);
    }
    await a.api(full + '/registrations', 'POST', { guestName: 'Варя' });
    const { game: short } = await a.api<Schema['GameDetail']>(small);
    expect(short.roster.mainCount).toBe(3);
    expect((await detail()).game.roster).toEqual({ mainCount: 4, waitingCount: 0, capacity: 6, availableSeats: 2, canWaitlist: false });
    await idle();
    await timers(new Date(Date.parse(startsAt) - 86400_000 - 1000));
    expect(await tasks()).toEqual([]);
    const check = () => timers(new Date(Date.parse(startsAt) - 86400_000));
    await check();
    await check();
    expect(await tasks()).toEqual([expect.objectContaining({ gameId: short.gameId, kind: 'CHECK_BOOKING' })]);
    const sends = () => bot.calls.slice(start).filter(c => c.method === 'sendMessage').map(c => c.body);
    expect(sends()).toEqual([expect.objectContaining({ chat_id: north.id, text: expect.stringContaining('Классика') })]);

    const [fifth, sixth, seventh, eighth] = north.players.slice(2, 6);
    for (const user of [fifth, sixth, seventh, eighth]) await add(full, user);
    await idle();
    const { game, lineup, management } = await detail();
    expect(management).toMatchObject({ prebooked: true, capacity: 8 });
    expect(game.roster).toEqual({ mainCount: 6, waitingCount: 2, capacity: 6, availableSeats: 0, canWaitlist: true });
    expect(lineup!.waitlist.map(p => p.displayName)).toEqual([seventh.first_name, eighth.first_name]);
    await a.api(full, 'PATCH', { expectedVersion: game.version, confirmedStartsAt: game.conditions.startsAt,
      fields: { startsAt: date(2, '20:30'), venue: 'Новый зал' } });
    await idle();
    expect((await detail()).lineup).toEqual(lineup);
    const edited = bot.post(north.id, original.message.message_id);
    expect(edited.text).toContain('20:30');
    expect(edited.text).toContain('Новый зал');
    const mentions = (text: string) => text.match(/tg:\/\/user\?id=\d+/g);
    const main = [dima, yulia, petya, fifth, sixth];
    const mention = (u: typeof dima) => 'tg://user?id=' + u.id;
    expect(sends()).toHaveLength(2);
    const change = sends()[1].text;
    expect(change).toMatch(/Изменения в игре.*19:30 → .*20:30.*Кафе → Новый зал.*Варя · легионер.*Резерв:/s);
    expect(mentions(change)).toEqual([...main, seventh, eighth].map(mention));
    await timers(new Date(date(0, '12:00')));
    await timers(new Date(date(2, '11:59')));
    expect(sends()).toHaveLength(2);
    await timers(new Date(date(2, '12:00')));
    await timers(new Date(date(2, '12:00')));
    await idle();
    expect(sends()).toHaveLength(3);
    const reminder = sends()[2];
    expect(reminder.chat_id).toBe(north.id);
    expect(reminder.text).toContain('Варя · легионер');
    expect(reminder.text).not.toContain('Резерв:');
    expect(mentions(reminder.text)).toEqual(main.map(mention));
    expect(bot.calls.slice(start).filter(c => /^(send|edit)/.test(c.method)).every(c => c.body.chat_id === north.id)).toBe(true);
    expect(bot.post(bridges.id)).toEqual(other);
    expect(await b.api(b1)).toEqual(before);
    await Promise.all([a.close(), b.close()]);
  });

  live('Порог, частичная бронь, отказ, повтор и недобор', async ({ backend, page, context, browser }) => {
    const { a, b, a1, a2 } = await week(backend);
    const detail = () => a.api<Schema['GameDetail']>(a1);
    const members = await a.api<Schema['Members']>(a.path + '/members');
    const players = north.players.map(user => members.items.find(m => m.displayName === user.first_name)!);
    const { gameId } = (await detail()).game;
    const add = (i: number) => a.api(a1 + '/registrations', 'POST', { memberId: players[i].memberId });
    const tasks = async () => (await a.api<Schema['Tasks']>(a.path + '/tasks')).items
      .filter(t => t.gameId === gameId && t.status === 'OPEN');
    for (let i = 0; i < 3; i++) await add(i);
    expect(await tasks()).toEqual([]);
    await backend.idle();
    const beforeThreshold = backend.bot.calls.length;
    await add(3);
    const threshold = await tasks();
    expect(threshold).toEqual([expect.objectContaining({ kind: 'BOOK_NOW' })]);
    await add(4);
    expect((await tasks()).map(t => t.taskId)).toEqual([threshold[0].taskId]);
    await backend.idle();
    expect(backend.bot.calls.slice(beforeThreshold).filter(c => c.method === 'sendMessage')).toEqual([]);

    await openApp(page, backend.url, dima, a.key);
    await tap(page, 'Все игры');
    await tap(page, 'Управление');
    await openTask(page, /60 секунд.*Минимум для брони набран/);
    await context.route('https://example.org/**', route => route.fulfill({ body: 'Организатор' }));
    const popup = page.waitForEvent('popup');
    await dialog(page).getByRole('link', { name: /Открыть регистрацию/ }).tap();
    await (await popup).close();
    expect((await a.api<Schema['GameDetail']>(a2)).game.bookingStatus).toBe('NOT_REQUESTED');
    await button(page, 'Обновить расписание').tap();
    await openTask(page, /Свояк.*5 из 8.*Минимум для брони набран/);
    await button(page, 'Отметить отправку заявки').tap();
    await expect(dialog(page)).toContainText('Ждём ответ');
    const seats = dialog(page).getByLabel('Подтверждено мест');
    await button(page, 'Подтвердить бронь').tap();
    await seats.fill('6');
    await button(page, 'Бронь подтверждена').tap();
    // The other game already shows 5/6 before this booking is saved.
    await expect(gameRow(page, 'Свояк')).toContainText('5/6');
    await add(5);
    await add(6);
    const full = await detail();
    expect(full.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 1, availableSeats: 0, canWaitlist: true });
    expect(full.lineup!.waitlist[0].memberId).toBe(players[6].memberId);
    await button(page, 'Ещё').tap();
    await button(page, 'Обновить игру').tap();
    await expect(dialog(page)).toContainText('6/6');
    await button(page, 'Отметить отказ').tap();
    await button(page, 'Подтвердить отказ').tap();
    await expect(dialog(page)).toContainText('В брони отказано');
    const player = await browser.newPage();
    await openApp(player, backend.url, north.players[0], a.key);
    const card = player.getByRole('article').filter({ hasText: 'Свояк' });
    await card.getByRole('button', { name: 'Выписаться' }).tap();
    await expect(card).toHaveCount(0);
    await player.close();
    const frozen = await detail();
    expect(frozen.lineup).toEqual({ ...full.lineup, main: full.lineup!.main.slice(1) });
    expect(frozen.game.actions.canJoin).toBe(false);
    await button(page, 'Ещё').tap();
    await button(page, 'Обновить игру').tap();
    await expect(dialog(page)).toContainText('5/8');
    await button(page, 'Повторная заявка отправлена').tap();
    await expect(dialog(page)).toContainText('Ждём ответ');
    expect((await detail()).lineup!.main.at(-1)).toEqual(full.lineup!.waitlist[0]);
    await add(7);
    await button(page, 'Ещё').tap();
    await button(page, 'Обновить игру').tap();
    await expect(dialog(page)).toContainText('7/8');
    const before = await detail();
    await button(page, 'Подтвердить бронь').tap();
    await seats.fill('6');
    await button(page, 'Бронь подтверждена').tap();
    await expect(dialog(page)).toContainText('7/6');
    expect(await tasks()).toEqual([]);
    const late = await detail();
    expect(late.lineup).toEqual(before.lineup);
    expect(late.game.actions.canJoin).toBe(true);
    await button(page, 'Изменить число мест').tap();
    await seats.fill('8');
    await button(page, 'Обновить бронь').tap();
    await expect(dialog(page)).toContainText('7/8');
    await button(page, 'Состав').tap();
    for (const member of players.slice(1, 5)) {
      const remove = button(page, 'Снять ' + member.displayName);
      await remove.tap();
      await dialog(page).getByLabel('Причина снятия').selectOption('BY_REQUEST');
      await button(page, 'Подтвердить снятие').tap();
      await expect(remove).toHaveCount(0);
    }
    await button(page, 'Обновить расписание').tap();
    await openTask(page, /Свояк.*Проверь число мест/);
    await expect(dialog(page)).toContainText('До минимума не хватает 1');
    expect((await detail()).game).toMatchObject({ bookingStatus: 'CONFIRMED', confirmedSeats: 8, roster: { mainCount: 3 } });
    await backend.idle();
    await Promise.all([a.close(), b.close()]);
  });

  live('Шаблон, публикация, два редактора, срок и отмена одной из двух игр', async ({ backend, page, browser }) => {
    const { a, b, a1 } = await week(backend);
    const { bot, idle, url } = backend;
    const secondTeam = bot.post(bridges.id);
    const original = bot.post(north.id);
    const otherGame = await a.api<Schema['GameDetail']>(a1);
    const day = localTime(otherGame.game.conditions.startsAt, 'Europe/Moscow').slice(0, 10);
    const title = 'Марафон';
    const start = bot.calls.length;
    const messages = () => bot.calls.slice(start).filter(c => c.method === 'sendMessage').map(c => c.body.text);

    await openApp(page, url, dima, a.key);
    await tap(page, 'Все игры');
    await tap(page, 'Настройки');
    await button(page, 'Шаблоны').tap();
    await dialog(page).getByLabel('Организатор', { exact: true }).fill('Клуб');
    await dialog(page).getByLabel('Серия', { exact: true }).fill('Зима');
    await dialog(page).getByLabel('Минимум для брони').fill('4');
    await dialog(page).getByLabel('Лимит мест').fill('4');
    await dialog(page).getByLabel('Включить резерв').check();
    await dialog(page).getByLabel('Срок заявки').fill('60');
    await dialog(page).getByLabel('За два часа').check();
    await button(page, 'Сохранить шаблон').tap();
    await expect(dialog(page)).toContainText('Шаблон «Зима» сохранён');
    await button(page, '‹ Все игры').tap();
    await tap(page, 'Управление');
    await button(page, '＋ Игра').tap();
    await button(page, /Создать вручную/).tap();
    const field = (name: string) => dialog(page).getByLabel(name, { exact: true });
    await field('Шаблон').selectOption({ label: 'Клуб · Зима' });
    await expect(field('Лимит мест')).toHaveValue('4');
    await field('Название').fill(title);
    const date = day.split('-').reverse().join('.');
    await field('Начало').fill(date + ' 20:00');
    await expect(field('Срок подачи заявки')).toHaveValue(date + ' 19:00');
    await field('Площадка').fill('Клуб');
    await field('Адрес').fill('Невский, 10');
    await field('Я тоже играю').check();
    await button(page, 'Сохранить черновик').tap();
    await button(page, 'Предпросмотр · 1').tap();
    await expect(dialog(page)).toContainText('К публикации');
    await expect(dialog(page)).not.toContainText('Свояк');
    const [published] = await Promise.all([
      page.waitForResponse(r => r.url().endsWith(a.path + '/schedule/publish')),
      button(page, /Опубликовать/).tap(),
    ]);
    await expect(dialog(page)).toContainText('Игры сохранены');
    const { gameIds }: Schema['Publication'] = await published.json();
    expect(gameIds).toHaveLength(1);
    const [id] = gameIds;
    const path = a.path + '/games/' + id;
    const detail = () => a.api<Schema['GameDetail']>(path);
    expect((await detail()).game.roster).toEqual({ mainCount: 1, capacity: 4, waitingCount: 0, availableSeats: 3, canWaitlist: false });
    await idle();
    const publishedPost = bot.post(north.id);
    expect(publishedPost.message.message_id).not.toBe(original.message.message_id);
    expect(publishedPost.text).toContain(title);

    const other = await browser.newPage();
    await openApp(other, url, north.admin, a.key);
    await tap(other, 'Все игры');
    await tap(other, 'Управление');
    await dialog(other).getByRole('group', { name: 'Недели расписания' }).getByRole('button').nth(1).tap();
    for (const p of [page, other]) {
      await gameRow(p, title).locator('.schedule-toggle').tap();
      await button(p, 'Ещё').tap();
      await gameRow(p, title).getByRole('button', { name: 'Изменить', exact: true }).tap();
      await dialog(p).getByLabel('Начало', { exact: true }).fill(date + (p === page ? ' 20:30' : ' 21:00'));
      await button(p, 'Проверить изменения').tap();
    }
    await button(page, 'Подтвердить изменения').tap();
    await expect(dialog(page)).toContainText('Изменения сохранены');
    const saved = await detail();
    expect(Date.parse(saved.game.conditions.startsAt)).toBe(Date.parse(day + 'T20:30:00+03:00'));
    const [conflict] = await Promise.all([
      other.waitForResponse(r => r.url().endsWith(path) && r.request().method() === 'PATCH'),
      button(other, 'Подтвердить изменения').tap(),
    ]);
    expect(conflict.status()).toBe(409);
    await expect(dialog(other).getByRole('alert')).toContainText('Условия изменились');
    await expect(gameRow(other, title)).toContainText('20:30');
    expect(await detail()).toEqual(saved);
    await other.close();
    await idle();
    expect(messages().filter(m => /Изменения в игре.*Марафон/s.test(m))).toEqual([expect.stringMatching(/20:00.*→.*20:30/)]);
    await backend.verifySlots(id);

    const julia = await login(url, yulia, a.key);
    await julia.api(path + '/registrations/me', 'PUT');
    await gameRow(page, title).locator('.schedule-toggle').tap();
    await button(page, 'Состав').tap();
    await button(page, /Добавить в (состав|резерв)/).tap();
    await button(page, 'Легионер').tap();
    await field('Имя легионера').fill('Маша');
    await button(page, 'Записать легионера').tap();
    await expect(dialog(page)).toContainText('3. Маша · легионер');
    await button(page, /Добавить в (состав|резерв)/).tap();
    await button(page, 'Легионер').tap();
    await field('Имя легионера').fill('Маша');
    await dialog(page).getByLabel('Кто пригласил').selectOption({ label: yulia.first_name });
    await button(page, 'Записать легионера').tap();
    const remove = button(page, 'Снять легионера «Маша»');
    await expect(remove).toHaveCount(2);
    const [, , firstMasha, secondMasha] = (await detail()).lineup!.main;
    expect(firstMasha.registrationId).not.toBe(secondMasha.registrationId);
    await remove.first().tap();
    await expect(dialog(page)).toContainText('Снять легионера «Маша» с игры «Марафон»?');
    await dialog(page).getByLabel('Причина снятия').selectOption('BY_REQUEST');
    await button(page, 'Подтвердить снятие').tap();
    await expect(remove).toHaveCount(1);
    expect((await detail()).lineup!.main[2]).toEqual(secondMasha);
    await julia.api(path + '/registrations/' + secondMasha.registrationId + '?reason=BY_REQUEST', 'DELETE', undefined, 403);

    const player = await browser.newPage();
    await openApp(player, url, yulia, a.key);
    await tap(player, title);
    await expect(player.getByText('Маша · легионер', { exact: true })).toBeVisible();
    await expect(player.getByRole('button', { name: /\+\s*1|легионер|Управлять игрой/i })).toHaveCount(0);
    await tap(player, 'Выписаться');
    await expect.poll(async () => (await detail()).lineup!.main.slice(1)).toEqual([secondMasha]);
    await player.close();
    await julia.api(path + '/registrations/me', 'PUT');

    await backend.deadline(id);
    await button(page, 'Обновить расписание').tap();
    await openTask(page, /Срочно.*Марафон.*Срок подачи/);
    await expect(dialog(page)).toContainText('До минимума не хватает 1');
    expect((await detail()).game).toMatchObject({ status: 'PUBLISHED', bookingStatus: 'NOT_REQUESTED', bookingAtRisk: true });

    const peter = await login(url, petya, a.key);
    await peter.api(path + '/registrations/me', 'PUT');
    const reserve = await login(url, north.players[2], a.key);
    await reserve.api(path + '/registrations/me', 'PUT');
    await button(page, 'Ещё').tap();
    await button(page, 'Обновить игру').tap();
    await expect(dialog(page)).toContainText('4/4');
    await button(page, 'Напомнить').tap();
    await button(page, 'Подтвердить отправку').tap();
    await expect(dialog(page)).toContainText('Напоминание в очереди');
    const reminders = () => messages().filter(m => m.includes('Свободных мест:'));
    await expect.poll(() => reminders().length).toBe(1);
    expect(reminders()[0]).toContain('Маша · легионер');
    expect(reminders()[0].match(/tg:\/\/user\?id=\d+/g)).toEqual([dima, yulia, petya].map(u => 'tg://user?id=' + u.id));
    expect(reminders()[0]).not.toContain('Резерв:');

    await button(page, 'Состав').tap();
    await button(page, /Добавить в (состав|резерв)/).tap();
    await button(page, 'Легионер').tap();
    await field('Имя легионера').fill('Лера');
    await button(page, 'Записать легионера').tap();
    await expect(dialog(page)).toContainText('2. Лера · легионер');
    const before = await detail();
    expect(before.lineup!.waitlist).toHaveLength(2);
    await idle();
    const old = bot.post(north.id, publishedPost.message.message_id);
    expect(old.text).toContain('Маша · легионер');
    expect(old.text).toContain('Лера · легионер');
    const join = old.buttons.find(b => b.callback_data === 'j:' + id.replaceAll('-', ''));
    expect(join).toBeDefined();
    await button(page, 'Ещё').tap();
    await button(page, 'Отменить игру').tap();
    await field('Причина отмены (необязательно)').fill('Закрыта площадка');
    await button(page, 'Подтвердить отмену').tap();
    await expect(dialog(page)).toContainText('Игра отменена');
    await idle();
    await backend.verifySlots(id);
    const cancelled = await detail();
    expect(cancelled.game).toMatchObject({ status: 'CANCELLED', cancellationReason: 'Закрыта площадка' });
    expect(cancelled.snapshot!.lineup).toEqual(before.lineup);
    await membership(backend, north, 70, petya, 'left');
    await backend.webhook(callbackUpdate(71, old.message, north.players[3], join!.callback_data));
    await idle();
    expect(bot.calls.find(c => c.method === 'answerCallbackQuery' && c.body.callback_query_id === '71')?.body.text)
      .toContain('Игра отменена');
    await a.api(path + '/registrations', 'POST', { guestName: 'Опоздавший' }, 409);
    await a.api(path, 'PATCH', { expectedVersion: cancelled.game.version, fields: { note: 'Правка' } }, 409);
    await a.api(path + '/result', 'PUT', {
      expectedVersion: 0, attendedRegistrationIds: [], score: null, place: null, totalTeams: null,
    }, 409);
    expect(await detail()).toEqual(cancelled);
    await button(page, '‹ Все игры').tap();
    await tap(page, 'Архив');
    await tap(page, title);
    await expect(page.getByRole('article')).toContainText('Закрыта площадка');
    const snapshot = page.getByRole('region', { name: 'Запись на момент отмены' });
    await expect(snapshot.locator('ul')).toContainText('Петя');
    await expect(snapshot.locator('ul')).toContainText('Маша · легионер');
    await expect(snapshot.locator('ol')).toContainText('Лера · легионер');
    expect(messages().filter(m => m.includes('Игра отменена'))).toEqual([
      expect.stringMatching(/Марафон.*Закрыта площадка.*Маша · легионер.*Резерв:.*Игрок 10.*Лера · легионер/s),
    ]);
    const closed = bot.post(north.id, old.message.message_id);
    expect(closed.text.trim()).toBe('Запись закрыта');
    expect(closed.buttons).toEqual([{ text: 'Мои игры', url: expect.stringContaining('?startapp=' + a.key) }]);
    expect(bot.message(north.id, original.message.message_id)).toEqual(original.message);
    expect(await a.api(a1)).toEqual(otherGame);
    expect(bot.post(bridges.id)).toEqual(secondTeam);
    expect(bot.calls.slice(start).filter(c => /^(send|edit|pin|unpin)/.test(c.method)).every(c => c.body.chat_id === north.id)).toBe(true);
    await Promise.all([a.close(), b.close(), julia.close(), peter.close(), reserve.close()]);
  });

  live('Отмена без причины в архиве и уведомлении команды', async ({ backend, page }) => {
    const { a, b, a2 } = await week(backend);
    const { game } = await a.api<Schema['GameDetail']>(a2);
    const { title } = game.conditions;
    const start = backend.bot.calls.length;

    await openApp(page, backend.url, dima, a.key);
    await tap(page, 'Все игры');
    await tap(page, 'Управление');
    await dialog(page).getByRole('group', { name: 'Недели расписания' }).getByRole('button').nth(1).tap();
    await gameRow(page, title).locator('.schedule-toggle').tap();
    await button(page, 'Ещё').tap();
    await gameRow(page, title).getByRole('button', { name: 'Отменить игру' }).tap();
    await expect(dialog(page)).toContainText('Отменить «' + title + '»');
    await button(page, 'Подтвердить отмену').tap();
    await expect(dialog(page)).toContainText('Игра отменена');
    await backend.idle();

    const { game: cancelled } = await a.api<Schema['GameDetail']>(a2);
    expect(cancelled).toMatchObject({ status: 'CANCELLED', version: game.version + 1, cancellationReason: null });
    const notices = backend.bot.calls.slice(start).filter(c =>
      c.method === 'sendMessage' && c.body.chat_id === north.id && c.body.text.includes('Игра отменена'));
    expect(notices).toHaveLength(1);
    expect(notices[0].body.text).toContain(title);
    expect(notices[0].body.text).toContain('Состав:');
    expect(notices[0].body.text).not.toContain('Причина:');

    await button(page, '‹ Все игры').tap();
    await tap(page, 'Архив');
    await tap(page, title);
    const archive = page.getByRole('article', { name: title, exact: true });
    await expect(archive.getByRole('region', { name: 'Запись на момент отмены' })).toBeVisible();
    await expect(archive.locator('.archive-cancellation')).toHaveCount(0);
    await Promise.all([a.close(), b.close()]);
  });
});
