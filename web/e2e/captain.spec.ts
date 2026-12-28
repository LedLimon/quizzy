import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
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
  game.roster = { mainCount: 4, capacity: 8, waitingCount: 0 };
  const task = { ...tasks.items[1], gameId: game.gameId } as Schema['Task'];
  const items = [task];
  const reads: string[] = [];
  function counts() {
    game.roster.mainCount = lineup.main.length;
    game.roster.waitingCount = lineup.waitlist.length;
    game.rosterVersion++;
    game.actions.canJoin = game.bookingStatus !== 'DECLINED' && lineup.main.length <= game.roster.capacity;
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
      case '/tasks': return ok({ items });
      case '/members': return ok({ items: members });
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
        game.actions.canJoin = status !== 'DECLINED' && lineup.main.length <= game.roster.capacity;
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
  await expect(dialog(page).getByRole('heading', { name: /Требует внимания/ })).toBeVisible();
}

test('порог достигнут без участия капитана, переход к организатору не меняет бронь', async ({ page, context }) => {
  const { task, game, writes } = await setup(page);
  await context.route('https://example.org/**', route => route.fulfill({ body: 'Организатор' }));
  await open(page);
  await expect(button(page, /Пора бронировать/)).toHaveCount(1);
  await expect(button(page, /Пора бронировать/)).toContainText('4 из 8');
  await button(page, /Пора бронировать/).tap();
  await expect(dialog(page)).toContainText('4 из 8');
  await expect(dialog(page)).toContainText('21 дек');
  const popup = page.waitForEvent('popup');
  await dialog(page).getByRole('link', { name: /Открыть регистрацию/ }).tap();
  const external = await popup;
  await expect(external).toHaveURL(game.conditions.organizerUrl!);
  await external.close();
  expect(writes).toEqual([]);
  await button(page, 'Заявка отправлена').tap();
  await expect(dialog(page)).toContainText('Ждём ответ');
  expect(writes).toEqual([expect.objectContaining({ method: 'PUT', path: path + '/booking',
    body: { expectedVersion: 4, status: 'REQUESTED', confirmedSeats: null } })]);
  await button(page, /Расписание/).tap();
  await expect(dialog(page)).not.toContainText(task.message);
});

test('при росте состава задача остаётся одна и открывает актуальную игру', async ({ page }) => {
  const { task, fill } = await setup(page);
  await open(page);
  await expect(button(page, /Пора бронировать/)).toBeVisible();
  fill(5);
  task.message = 'Пора бронировать';
  await button(page, 'Обновить расписание').tap();
  await expect(button(page, /Пора бронировать/)).toContainText('5 из 8');
  await expect(button(page, /Пора бронировать/)).toHaveCount(1);
  await button(page, /Пора бронировать/).tap();
  await expect(dialog(page)).toContainText('5 из 8');
});

async function manage(page: Page) {
  await open(page);
  await button(page, 'Бронь и состав').tap();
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
  await dialog(page).getByLabel('Подтверждено мест').fill('6');
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page)).toContainText('7 в составе, подтверждено 6 мест');
  await fits(page);
  await button(page, 'Состав').tap();
  await expect(button(page, /^Снять /)).toHaveCount(7);
  await expect(button(page, 'Записать участника')).toHaveCount(0);
  await button(page, 'Бронь').tap();
  await dialog(page).getByLabel('Подтверждено мест').fill('8');
  await button(page, 'Обновить бронь').tap();
  await expect(dialog(page)).toContainText('7 из 8');
  await expect(dialog(page)).not.toContainText('Записи сохранены');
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
  await expect(dialog(page)).toContainText('6 из 6');
  await expect(dialog(page)).toContainText('Желаемый лимит · 8');
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('1. Рома');
  await expect(dialog(page)).toContainText('Добавить в резерв');
  fill(3, 0, 6);
  management.capacity = 8;
  items.push({ ...task, kind: 'LOW_ROSTER', message: 'Проверьте бронь' });
  await button(page, /Расписание/).tap();
  await button(page, /Проверьте бронь/).tap();
  await expect(dialog(page)).toContainText('3 из 6');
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
  await dialog(page).getByLabel('Подтверждено мест').fill('3');
  await expect(button(page, 'Бронь подтверждена')).toBeDisabled();
  expect(writes).toEqual([]);
  await dialog(page).getByLabel(/Согласен на состав/).check();
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page)).toContainText('3 из 3');
  await expect(dialog(page)).not.toContainText('До минимума не хватает');
  await expect(dialog(page)).not.toContainText('Проверьте число мест');
  expect(writes[0].body).toEqual({ expectedVersion: 4, confirmedSeats: 3, status: 'CONFIRMED', acceptBelowMinimum: true });
});

test('отказ сохраняет резерв после снятия игрока до повторной заявки', async ({ page }) => {
  const { fill, players, writes } = await setup(page);
  fill(6, 1, 6);
  await manage(page);
  await button(page, 'Получен отказ').tap();
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить отказ').tap();
  await expect(dialog(page)).toContainText('В брони отказано');
  await button(page, 'Состав').tap();
  await button(page, 'Снять Юля').tap();
  await expect(button(page, 'Подтвердить снятие')).toBeDisabled();
  await dialog(page).getByLabel('Причина снятия').selectOption('BY_REQUEST');
  await button(page, 'Подтвердить снятие').tap();
  await expect(dialog(page)).toContainText('5 из 6');
  await expect(dialog(page)).toContainText('1. Рома');
  await expect(button(page, 'Записать участника')).toHaveCount(0);
  expect(writes[1]).toMatchObject({ method: 'DELETE', path: path + '/registrations/' + players[0].registrationId + '?reason=BY_REQUEST' });
  await button(page, 'Бронь').tap();
  await button(page, 'Повторная заявка отправлена').tap();
  await expect(dialog(page)).toContainText('Ждём ответ');
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('6. Рома');
  await expect(dialog(page)).toContainText('Резерв · 0');
  expect(writes.map(r => r.body)).toEqual([{ expectedVersion: 4, confirmedSeats: null, status: 'DECLINED' },
    null, { expectedVersion: 5, confirmedSeats: null, status: 'REQUESTED' }]);
});

test('резерв нельзя скрыть, после роста лимита с 6 до 8 виден новый порядок', async ({ page }) => {
  const { fill, writes, game } = await setup(page);
  fill(6, 3, 6);
  await manage(page);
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
  await expect(dialog(page)).toContainText('Состав 8/8');
  expect(writes[0]).toMatchObject({ method: 'PATCH', path, body: {
    expectedVersion: 4, confirmedStartsAt: game.conditions.startsAt, fields: { capacity: 8 },
  } });
  await button(page, 'Бронь и состав').tap();
  await button(page, 'Состав').tap();
  await expect(dialog(page)).toContainText('7. Рома');
  await expect(dialog(page)).toContainText('8. Ева');
  await expect(dialog(page)).toContainText('1. Ира');
});

test('участник, гость с пригласившим и подтверждение внепланового напоминания', async ({ page }) => {
  const { players, writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  await dialog(page).getByLabel('Участник команды').selectOption(players[4].memberId!);
  await button(page, 'Записать участника').tap();
  await expect(dialog(page)).toContainText('5. Оля');
  await button(page, 'Гость').tap();
  await dialog(page).getByLabel('Имя гостя').fill(' Никита ');
  await dialog(page).getByLabel('Кто пригласил').selectOption(players[0].memberId!);
  await fits(page);
  await button(page, 'Записать гостя').tap();
  await expect(dialog(page)).toContainText('6. Никита · гость');
  expect(writes.map(r => r.body)).toEqual([{ memberId: players[4].memberId },
    { guestName: 'Никита', invitedBy: players[0].memberId }]);
  await button(page, 'Напомнить об игре').tap();
  await expect(dialog(page)).toContainText('чат «Север»');
  await button(page, 'Не отправлять').tap();
  expect(writes).toHaveLength(2);
  await button(page, 'Напомнить об игре').tap();
  await button(page, 'Подтвердить отправку').tap();
  await expect(dialog(page)).toContainText('Напоминание в очереди');
  expect(writes[2]).toMatchObject({ method: 'POST', path: path + '/reminders' });
  expect(new Set(writes.map(w => w.key)).size).toBe(3);
});

test('обновление участников исключает выбывшего игрока и пригласившего', async ({ page }) => {
  const { members, players, writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  const id = players[4].memberId!;
  await dialog(page).getByLabel('Участник команды').selectOption(id);
  await button(page, 'Гость').tap();
  await dialog(page).getByLabel('Имя гостя').fill('Никита');
  await dialog(page).getByLabel('Кто пригласил').selectOption(id);
  members.splice(members.findIndex(m => m.memberId === id), 1);
  await button(page, 'Обновить игру').tap();
  await expect(dialog(page).getByLabel('Кто пригласил')).toHaveValue('');
  await button(page, 'Участник').tap();
  await expect(dialog(page).getByLabel('Участник команды')).toHaveValue('');
  await expect(button(page, 'Записать участника')).toBeDisabled();
  await button(page, 'Гость').tap();
  await button(page, 'Записать гостя').tap();
  await expect(dialog(page)).toContainText('Никита · гость');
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
  await expect(page.getByRole('button', { name: /Пора бронировать/ })).toBeVisible();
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
  await expect(button(page, 'Подтвердить отмену')).toBeDisabled();
  await dialog(page).getByLabel('Причина отмены').fill('Площадка закрылась');
  await button(page, 'Подтвердить отмену').tap();
  await expect(dialog(page)).toHaveCount(0);
  expect(writes).toMatchObject([{ method: 'POST', path: path + '/cancel',
    body: { expectedVersion: game.version, reason: 'Площадка закрылась' } }]);
});

test('назначение на одну игру и передача без прав на команду', async ({ page }) => {
  const { reads, game, players, writes, detail, management } = await assignedCaptain(page);
  await page.getByRole('button', { name: 'Другая игра', exact: true }).tap();
  await expect(page.getByRole('link', { name: /Маршрут/ })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Управлять игрой' })).toHaveCount(0);
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await page.getByRole('button', { name: /Пора бронировать/ }).tap();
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
  await page.getByRole('button', { name: /Пора бронировать/ }).tap();
  await expect(dialog(page)).toContainText('Капитан · Юля');
  await expect(button(page, 'Напомнить об игре')).toHaveCount(0);
});

test('смена капитана между открытием формы и подтверждением блокирует отправку', async ({ page }) => {
  const { game, writes, detail } = await assignedCaptain(page);
  await page.getByRole('button', { name: /Пора бронировать/ }).tap();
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
  await dialog(page).getByLabel('Подтверждено мест').fill('6');
  fill(7);
  await button(page, 'Бронь подтверждена').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('состав изменились');
  await expect(dialog(page)).toContainText('7 из 8');
  expect(writes).toEqual([]);
});

test('после успешной записи и ошибки чтения повтор обновляет только состав', async ({ page }) => {
  const { writes } = await setup(page);
  await manage(page);
  await button(page, 'Состав').tap();
  await button(page, 'Гость').tap();
  await dialog(page).getByLabel('Имя гостя').fill('Маша');
  await page.route('**' + root + path, route => writes.length === 1 ? route.abort() : route.fallback(), { times: 2 });
  await button(page, 'Записать гостя').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Не удалось обновить игру');
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('5. Маша');
  expect(writes.map(r => r.body)).toEqual([{ guestName: 'Маша' }]);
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
  await expect(button(page, /Пора бронировать/)).toBeVisible();
  await expect(dialog(page)).not.toContainText('Чужая задача');
  await expect(dialog(page)).not.toContainText('Готово');
  await button(page, /Пора бронировать/).tap();
  await expect(page.getByText(/Нет доступа/)).toBeVisible();
  expect(writes).toEqual([]);
});
