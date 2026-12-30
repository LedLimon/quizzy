import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import gameExample from '../../contracts/examples/game.json' with { type: 'json' };
import lastSeat from '../../contracts/examples/last-seat.json' with { type: 'json' };
import waitlist from '../../contracts/examples/waitlist.json' with { type: 'json' };
import left from '../../contracts/examples/left.json' with { type: 'json' };
import leftWaitlist from '../../contracts/examples/left-waitlist.json' with { type: 'json' };
import leaveRequiresCaptain from '../../contracts/examples/leave-requires-captain.json' with { type: 'json' };
import staleLeave from '../../contracts/examples/stale-leave.json' with { type: 'json' };
import cancelled from '../../contracts/examples/cancelled-game.json' with { type: 'json' };
import { csrfToken, games, me, mockTelegram } from './telegram';

type Game = Schema['Game'];
const monday = new Date('2026-12-21T09:00:00Z');
const northPath = `/api/v1/teams/${lastSeat.teamId}/games/${lastSeat.gameId}`;
const registrationPath = northPath + '/registrations/me';
const leaveCutoff = Date.parse(gameExample.game.conditions.startsAt) - 60 * 60 * 1000;
const captainHint = /выписаться.*капитан/i;

function nav(page: Page, name: string) {
  return page.getByRole('navigation', { name: 'Разделы' }).getByRole('button', { name });
}

function card(page: Page, team: string) {
  return page.getByRole('article').filter({ hasText: team });
}

function change(game: Game, result: Schema['RegistrationChange']) {
  game.myRegistration = result.registration.status === 'LEFT' ? null : result.registration;
  game.roster = result.roster;
  game.rosterVersion = result.rosterVersion;
  game.bookingStatus = result.bookingStatus;
  game.actions.canJoin = !game.myRegistration;
  game.actions.canLeave = !!game.myRegistration;
  game.actions.warnBeforeLeave = game.myRegistration?.status === 'MAIN' && game.bookingStatus === 'CONFIRMED';
}

async function serveSchedule(page: Page, options: { northJoined?: boolean; otherJoined?: boolean } = {}) {
  await mockTelegram(page);
  const detail = structuredClone(gameExample) as Schema['GameDetail'];
  const north = detail.game;
  const other = structuredClone(games.items[1]) as Game;
  if (!options.northJoined) {
    north.myRegistration = null;
    north.roster = { mainCount: 5, capacity: 6, waitingCount: 0, availableSeats: 1, canWaitlist: false };
    north.rosterVersion = 17;
    north.actions = { ...north.actions, canJoin: true, canLeave: false, warnBeforeLeave: false };
    detail.lineup!.main.shift();
    detail.lineup!.waitlist = [];
  }
  if (!options.otherJoined) {
    other.myRegistration = null;
    other.actions = { ...other.actions, canJoin: true, canLeave: false };
  }
  const items = [other, north];

  await page.route(/\/api\/v1\/games(?:\?|$)/, route => {
    const team = new URL(route.request().url()).searchParams.get('teamId');
    return route.fulfill({ json: { items: items.filter(game => !team || game.teamId === team), nextCursor: null } });
  });
  await page.route('**/api/v1/me/games', route => {
    const registered = items.filter(game => game.myRegistration);
    return route.fulfill({ json: {
      items: registered.map(game => ({
        game,
        overlaps: registered.filter(other => other !== game && other.conditions.startsAt === game.conditions.startsAt).map(other => ({
          teamId: other.teamId, gameId: other.gameId, status: other.myRegistration?.status,
        })),
      })),
      nextCursor: null,
    } });
  });
  await page.route('**' + northPath, route => route.fulfill({ json: detail }));
  return { north, other, items, detail };
}

for (const failure of ['HTTP 500', 'disconnect']) {
  test(`opens a card and retries the profile after ${failure} on focus`, async ({ page }) => {
    await page.clock.setFixedTime(monday);
    const { detail } = await serveSchedule(page, { northJoined: true });
    let profiles = 0;
    let cards = 0;
    await page.route('**/api/v1/me', route => {
      if (++profiles !== 2) return route.fulfill({ json: me });
      return failure === 'disconnect' ? route.abort('internetdisconnected') : route.fulfill({ status: 500 });
    });
    await page.route('**' + northPath, route => {
      cards++;
      return route.fulfill({ json: detail });
    });
    await page.goto('/');
    const open = card(page, 'Север').getByRole('button', { name: '60 секунд' });
    await expect(open).toBeVisible();
    await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    await expect(page.getByRole('alert')).toHaveText('Не удалось обновить профиль');
    await open.tap();
    await expect.poll(() => cards).toBe(1);
    await expect(page.getByRole('heading', { name: 'Состав · 6/6' })).toBeVisible();
    await expect(page.getByText('Загружаем карточку…')).toHaveCount(0);
    expect(profiles).toBe(2);
    await page.getByRole('button', { name: 'Повторить' }).tap();
    await expect(page.getByRole('alert')).toHaveCount(0);
    await expect.poll(() => [profiles, cards]).toEqual([3, 2]);
  });
}

test('keeps a pending card across a poll and discards a late profile after access denial', async ({ page }) => {
  await page.clock.install({ time: monday });
  await page.clock.pauseAt(new Date(monday.getTime() + 1000));
  await serveSchedule(page, { northJoined: true });
  let deny!: () => void;
  const heldCard = new Promise<void>(resolve => { deny = resolve; });
  let cards = 0;
  await page.route('**' + northPath, async route => {
    cards++;
    await heldCard;
    await route.fulfill({ status: 403, json: { code: 'FORBIDDEN' } });
  });
  await page.goto('/');
  await expect(card(page, 'Север')).toBeVisible();
  await page.clock.runFor(14000);
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await expect.poll(() => cards).toBe(1);
  const refreshed = page.waitForRequest('**/api/v1/me/games');
  await page.clock.runFor(1000);
  await refreshed;
  let release!: () => void;
  const heldProfile = new Promise<void>(resolve => { release = resolve; });
  await page.route('**/api/v1/me', async route => {
    await heldProfile;
    await route.fulfill({ json: me });
  });
  const pending = page.waitForRequest('**/api/v1/me');
  await page.evaluate(() => {
    window.dispatchEvent(new Event('blur'));
    window.dispatchEvent(new Event('focus'));
  });
  const request = await pending;
  const aborted = page.waitForEvent('requestfailed', failed => failed === request);
  deny();
  await expect(page.getByRole('alert')).toContainText('Нет доступа');
  release();
  await aborted;
  expect(cards).toBe(1);
  await expect(page.getByRole('navigation')).toHaveCount(0);
  await expect(page.getByRole('article')).toHaveCount(0);
});

test('finishes two slow schedule pages across repeated profile polls', async ({ page }) => {
  await page.clock.install({ time: monday });
  await page.clock.pauseAt(new Date(monday.getTime() + 1000));
  const { north, other } = await serveSchedule(page, { northJoined: true, otherJoined: true });
  const cursors: (string | null)[] = [];
  let profiles = 0;
  await page.route('**/api/v1/me', route => {
    profiles++;
    return route.fulfill({ json: { ...me, teams: profiles % 2 ? me.teams : [...me.teams].reverse() } });
  });
  let release!: () => void;
  await page.route(/\/api\/v1\/me\/games(?:\?|$)/, async route => {
    const cursor = new URL(route.request().url()).searchParams.get('cursor');
    cursors.push(cursor);
    await new Promise<void>(resolve => { release = resolve; });
    await route.fulfill({ json: {
      items: [{ game: cursor ? other : north, overlaps: [] }], nextCursor: cursor ? null : 'second',
    } });
  });
  await page.goto('/');
  for (let cycle = 0; cycle < 2; cycle++) {
    await expect.poll(() => cursors.length).toBe(2 * cycle + 1);
    await page.clock.runFor(8000);
    release();
    await expect.poll(() => cursors.length).toBe(2 * cycle + 2);
    await page.clock.runFor(7000);
    await expect.poll(() => profiles).toBe(2 * cycle + 2);
    await page.clock.runFor(1000);
    other.conditions.title = 'Последняя игра ' + cycle;
    release();
    await expect(page.getByText(other.conditions.title)).toBeVisible();
    await expect(page.getByRole('article')).toHaveCount(2);
    await expect(page.getByText('Загружаем игры…')).toHaveCount(0);
    if (!cycle) await page.clock.runFor(14000);
  }
  expect(cursors).toEqual([null, 'second', null, 'second']);
});

test('takes the last seat once, confirms a booked exit and refreshes the open card and both tabs', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north, detail } = await serveSchedule(page);
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  const methods: string[] = [];
  await page.route('**' + registrationPath + '*', async route => {
    const request = route.request();
    methods.push(request.method());
    expect(request.headers()['x-csrf-token']).toBe(csrfToken);
    if (request.method() === 'PUT') {
      await held;
      const result = lastSeat as Schema['RegistrationChange'];
      change(north, result);
      detail.lineup!.main.push({ ...result.registration, memberId: me.teams[0].memberId, displayName: 'Дима' });
      await route.fulfill({ json: lastSeat });
    } else {
      expect(new URL(request.url()).searchParams.get('registrationId')).toBe(lastSeat.registration.registrationId);
      const result = { ...left, registration: { ...left.registration, registrationId: lastSeat.registration.registrationId } } as Schema['RegistrationChange'];
      change(north, result);
      detail.lineup!.main = detail.lineup!.main.filter(person => person.memberId !== me.teams[0].memberId);
      await route.fulfill({ json: result });
    }
  });
  await page.goto('/');
  await page.getByRole('button', { name: 'Посмотреть все игры' }).tap();
  await card(page, 'Север').getByRole('button', { name: 'Записаться' }).tap();
  const pending = card(page, 'Север').getByRole('button', { name: 'Отправляем…' });
  await expect(pending).toBeDisabled();
  await pending.evaluate((element: HTMLButtonElement) => element.click());
  release();
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
  await expect(page.getByRole('status')).toContainText('место 6 из 6');

  await nav(page, 'Мои игры').tap();
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await expect(page.getByRole('heading', { name: 'Состав · 6/6' })).toBeVisible();
  await expect(page.getByRole('listitem').filter({ hasText: 'Дима' })).toBeVisible();
  await page.getByRole('button', { name: 'Выписаться' }).tap();
  await expect(page.getByText('подтверждённое место может перейти', { exact: false })).toBeVisible();
  await page.getByRole('button', { name: 'Остаться в составе' }).tap();
  expect(methods).toEqual(['PUT']);
  await page.getByRole('button', { name: 'Выписаться' }).tap();
  await page.getByRole('button', { name: 'Подтвердить выход' }).tap();
  await expect(page.getByRole('status')).toContainText('Место перешло первому из резерва');
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toHaveCount(0);
  await expect(page.getByRole('listitem').filter({ hasText: 'Дима' })).toHaveCount(0);

  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(page.getByText('У вас пока нет записей')).toBeVisible();
  await nav(page, 'Все игры').tap();
  await expect(card(page, 'Север').getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
  expect(methods).toEqual(['PUT', 'DELETE']);
});

test('uses the server reserve position and refreshes it and promotion after returning from the background', async ({ page }) => {
  await page.clock.install({ time: monday });
  await page.clock.pauseAt(new Date(monday.getTime() + 1000));
  const { north, other } = await serveSchedule(page, { otherJoined: true });
  await page.route('**' + registrationPath, route => {
    const result = {
      ...waitlist, registration: { ...waitlist.registration, position: 2 },
      roster: { ...waitlist.roster, waitingCount: 2 },
    } as Schema['RegistrationChange'];
    change(north, result);
    return route.fulfill({ json: { ...result, message: 'Места закончились. Ты в резерве №2' } });
  });
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  await card(page, 'Север').getByRole('button', { name: 'Записаться' }).tap();
  await expect(card(page, 'Север').getByText('№2')).toBeVisible();
  await nav(page, 'Мои игры').tap();
  await expect(page.getByRole('article')).toHaveCount(2);
  await expect(card(page, 'Север').getByText('№2')).toBeVisible();
  await expect(card(page, other.teamName).getByText('В составе', { exact: true })).toBeVisible();
  await expect(page.getByText(/пересечение по времени/i)).toHaveCount(0);
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await expect(page.getByRole('button', { name: 'Выйти из резерва' })).toBeVisible();
  await expect(page.getByText(/пересечение по времени/i)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Показать обе игры' })).toHaveCount(0);

  const visibility = (hidden: boolean) => page.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
    document.dispatchEvent(new Event('visibilitychange'));
  }, hidden);
  await visibility(true);
  change(north, waitlist as Schema['RegistrationChange']);
  await page.clock.runFor(45000);
  await expect(card(page, 'Север').getByText('№2')).toBeVisible();
  await visibility(false);
  await expect(card(page, 'Север').getByText('№1')).toBeVisible();
  await page.clock.runFor(15000);
  change(north, {
    ...lastSeat, rosterVersion: 21, registration: { ...lastSeat.registration, registrationId: waitlist.registration.registrationId },
  } as Schema['RegistrationChange']);
  await page.clock.runFor(15000);
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
  await expect(page.getByText(/пересечение по времени/i)).toHaveCount(0);
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(page.getByRole('article')).toHaveCount(2);
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
  await expect(card(page, other.teamName).getByText('В составе', { exact: true })).toBeVisible();
  await expect(page.getByText(/пересечение по времени/i)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Показать все мои игры' })).toHaveCount(0);
});

for (const committed of [false, true]) {
  test(`reconciles an interrupted registration ${committed ? 'already applied' : 'before a retry'}`, async ({ page }) => {
    const { north } = await serveSchedule(page);
    const events: string[] = [];
    const keys: string[] = [];
    page.on('request', request => {
      const path = new URL(request.url()).pathname;
      if (path === northPath) events.push('detail');
      if (path === registrationPath) {
        events.push('command');
        keys.push(request.headers()['idempotency-key']);
      }
    });
    await page.route('**' + registrationPath, route => {
      if (keys.length === 1) {
        if (committed) change(north, lastSeat as Schema['RegistrationChange']);
        return route.abort('timedout');
      }
      change(north, lastSeat as Schema['RegistrationChange']);
      return route.fulfill({ json: lastSeat });
    });
    await page.goto('/');
    await nav(page, 'Все игры').tap();
    await card(page, 'Север').getByRole('button', { name: 'Записаться' }).tap();
    if (committed) {
      await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Повторить запрос' })).toHaveCount(0);
      expect(events).toEqual(['command', 'detail']);
    } else {
      await expect(page.getByRole('alert')).toContainText('Не удалось подтвердить результат');
      await page.getByRole('button', { name: 'Повторить запрос' }).tap();
      await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
      expect(events).toEqual(['command', 'detail', 'detail', 'command']);
      expect(keys[1]).toBe(keys[0]);
    }
  });
}

test('keeps the reconciled conditions in the card and list when refresh fails after retry', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north } = await serveSchedule(page);
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const ticket = card(page, 'Север');
  await ticket.getByRole('button', { name: north.conditions.title }).tap();
  await page.route('**' + registrationPath, route => {
    north.version++;
    north.conditions.title = 'Новая площадка';
    return route.abort('timedout');
  }, { times: 1 });
  await ticket.getByRole('button', { name: 'Записаться' }).tap();
  await expect(ticket).toContainText('Новая площадка');
  await page.route('**' + registrationPath, async route => {
    await page.route('**' + northPath, r => r.fulfill({ status: 500 }));
    await page.route('**/api/v1/games?*', r => r.fulfill({ status: 500 }));
    return route.fulfill({ json: lastSeat });
  });
  await ticket.getByRole('button', { name: 'Повторить запрос' }).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось обновить карточку');
  await expect(ticket).toContainText('В составе');
  await expect(ticket).toContainText('Новая площадка');
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить игры');
  await expect(ticket).toContainText('В составе');
  await expect(ticket).toContainText('Новая площадка');
});

for (const fresh of ['card', 'list']) {
  test(`syncs a fresh ${fresh} after signup retry when the other refresh fails`, async ({ page }) => {
    await page.clock.setFixedTime(monday);
    const { north } = await serveSchedule(page);
    await page.goto('/');
    await nav(page, 'Все игры').tap();
    const ticket = card(page, 'Север');
    await ticket.getByRole('button', { name: north.conditions.title }).tap();
    await page.route('**' + registrationPath, route => route.abort('timedout'), { times: 1 });
    await ticket.getByRole('button', { name: 'Записаться' }).tap();
    await page.route('**' + registrationPath, async route => {
      change(north, lastSeat as Schema['RegistrationChange']);
      north.version++;
      north.conditions.title = 'Перенос после записи';
      await page.route(fresh === 'card' ? '**/api/v1/games?*' : '**' + northPath, r => r.fulfill({ status: 500 }));
      return route.fulfill({ json: lastSeat });
    });
    await ticket.getByRole('button', { name: 'Повторить запрос' }).tap();
    await expect(ticket).toContainText('Перенос после записи');
    await expect(ticket).toContainText('В составе');
    await page.getByRole('button', { name: 'К расписанию' }).tap();
    await expect(ticket).toContainText('Перенос после записи');
    await expect(ticket).toContainText('В составе');
  });
}

test('keeps a card read during signup even if the following reads are stale', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north, detail } = await serveSchedule(page);
  const stale = structuredClone(detail);
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  await page.route('**' + registrationPath, async route => {
    await held;
    await route.fulfill({ json: lastSeat });
  });
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const ticket = card(page, 'Север');
  await ticket.getByRole('button', { name: 'Записаться' }).tap();
  north.conditions.title = 'Новое название';
  north.version++;
  await ticket.getByRole('button', { name: stale.game.conditions.title }).tap();
  await expect(ticket).toContainText('Новое название');
  await page.route('**' + northPath, r => r.fulfill({ json: stale }));
  await page.route('**/api/v1/games?*', r => r.fulfill({ json: { items: [stale.game], nextCursor: null } }));
  const refreshed = page.waitForResponse('**' + northPath);
  release();
  await refreshed;
  await expect(ticket).toContainText('В составе');
  await expect(ticket).toContainText('Новое название');
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(ticket).toContainText('В составе');
  await expect(ticket).toContainText('Новое название');
});

test('a stale personal schedule cannot put a game back after leaving', async ({ page }) => {
  const { other } = await serveSchedule(page, { northJoined: true, otherJoined: true });
  await page.route('**' + registrationPath + '?*', route => {
    other.conditions.title = 'Обновлённое расписание';
    return route.fulfill({ json: left });
  });
  await page.goto('/');
  await card(page, 'Север').getByRole('button', { name: 'Выписаться' }).tap();
  await page.getByRole('button', { name: 'Подтвердить выход' }).tap();
  await expect(page.getByText('Обновлённое расписание')).toBeVisible();
  await expect(card(page, 'Север')).toHaveCount(0);
  await expect(card(page, other.teamName).getByText('В составе', { exact: true })).toBeVisible();
});

test('keeps a booked seat when confirmation crosses the hourly cutoff', async ({ page }) => {
  await page.clock.setFixedTime(new Date(leaveCutoff - 60_000));
  const { north, detail, other } = await serveSchedule(page, { northJoined: true, otherJoined: true });
  other.conditions.startsAt = new Date(Date.parse(north.conditions.startsAt) + 2 * 60 * 60 * 1000).toISOString();
  const registrationId = north.myRegistration!.registrationId;
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  await page.route('**' + northPath, async route => {
    if (!north.actions.canLeave) await held;
    await route.fulfill({ json: detail });
  });
  await page.route('**' + registrationPath + '?*', route => {
    const request = route.request();
    expect(request.method()).toBe('DELETE');
    expect(Object.fromEntries(new URL(request.url()).searchParams)).toEqual({
      registrationId, expectedStatus: 'MAIN', expectedWarnBeforeLeave: 'true',
    });
    north.actions.canLeave = false;
    north.actions.warnBeforeLeave = false;
    return route.fulfill({ status: 409, json: leaveRequiresCaptain });
  });

  await page.goto('/');
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await page.getByRole('button', { name: 'Выписаться' }).tap();
  const confirm = page.getByRole('button', { name: 'Подтвердить выход' });
  await expect(confirm).toBeVisible();
  await page.clock.setFixedTime(new Date(leaveCutoff));
  const refreshed = page.waitForResponse(response => response.url().endsWith(northPath));
  await confirm.tap();
  try {
    await expect(page.getByRole('alert')).toContainText(captainHint);
    await expect(confirm).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Выписаться' })).toHaveCount(0);
  } finally {
    release();
  }
  await refreshed;
  await expect(page.getByText('В составе', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Состав · 6/6' })).toBeVisible();
  await expect(page.getByText('Капитан · Дима')).toBeVisible();

  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(card(page, 'Север').getByText(captainHint)).toBeVisible();
  await expect(card(page, other.teamName).getByText('В составе', { exact: true })).toBeVisible();
  await expect(card(page, other.teamName).getByRole('button', { name: 'Выписаться' })).toBeVisible();

  north.conditions.startsAt = other.conditions.startsAt;
  north.version++;
  north.actions.canLeave = true;
  north.actions.warnBeforeLeave = true;
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await expect(page.getByRole('button', { name: 'Выписаться' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);

  await page.clock.setFixedTime(new Date(Date.parse(north.conditions.startsAt) - 59 * 60_000));
  north.actions.canLeave = false;
  north.actions.warnBeforeLeave = false;
  await page.reload();
  await expect(card(page, 'Север').getByText(captainHint)).toBeVisible();
  await expect(card(page, 'Север').getByRole('button', { name: 'Выписаться' })).toHaveCount(0);
});

for (const promoted of [false, true]) {
  test(`keeps the hourly cutoff specific to the main roster when reserve is ${promoted ? 'promoted' : 'unchanged'}`, async ({ page }) => {
    await page.clock.setFixedTime(new Date(leaveCutoff));
    const { north, detail, other } = await serveSchedule(page, { northJoined: true, otherJoined: true });
    change(north, waitlist as Schema['RegistrationChange']);
    const lineup = detail.lineup!;
    const player = { ...lineup.main[0], registrationId: waitlist.registration.registrationId };
    lineup.main[0] = { ...lineup.waitlist[0], registrationId: lineup.main[0].registrationId };
    lineup.waitlist = [player];
    await page.route('**' + registrationPath + '?*', route => {
      const request = route.request();
      expect(request.method()).toBe('DELETE');
      expect(Object.fromEntries(new URL(request.url()).searchParams)).toEqual({
        registrationId: waitlist.registration.registrationId, expectedStatus: 'WAITLIST', expectedWarnBeforeLeave: 'false',
      });
      if (promoted) {
        north.myRegistration = { registrationId: waitlist.registration.registrationId, status: 'MAIN', position: null };
        north.rosterVersion++;
        north.roster = { ...north.roster, waitingCount: 0 };
        north.actions.canLeave = false;
        lineup.main[0] = player;
        lineup.waitlist = [];
        return route.fulfill({ status: 409, json: staleLeave });
      }
      change(north, leftWaitlist as Schema['RegistrationChange']);
      lineup.waitlist = [];
      return route.fulfill({ json: leftWaitlist });
    });
    await page.goto('/');
    await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
    await expect(page.getByText('В резерве', { exact: true })).toBeVisible();
    await expect(page.getByText(captainHint)).toHaveCount(0);
    await page.getByRole('button', { name: 'Выйти из резерва' }).tap();
    if (promoted) {
      await expect(page.getByRole('alert')).toContainText('Запись изменилась');
      await expect(page.getByText(captainHint)).toBeVisible();
      await expect(page.getByText('В составе', { exact: true })).toBeVisible();
      await expect(page.getByRole('listitem').filter({ hasText: 'Дима' })).toBeVisible();
      await expect(page.getByRole('button', { name: /Выписаться|Выйти из резерва/ })).toHaveCount(0);
    } else {
      await expect(page.getByRole('status')).toContainText(leftWaitlist.message);
      await expect(page.getByText('В резерве', { exact: true })).toHaveCount(0);
      await expect(page.getByRole('heading', { name: 'Состав · 6/6' })).toBeVisible();
    }
    await page.getByRole('button', { name: 'К расписанию' }).tap();
    await expect(card(page, 'Север')).toHaveCount(promoted ? 1 : 0);
    await expect(card(page, other.teamName).getByText('В составе', { exact: true })).toBeVisible();
  });
}

test('does not automatically remove a replacement registration after a stale leave', async ({ page }) => {
  const { north } = await serveSchedule(page, { northJoined: true });
  const sent: string[] = [];
  await page.route('**' + registrationPath + '?*', route => {
    sent.push(new URL(route.request().url()).searchParams.get('registrationId')!);
    change(north, lastSeat as Schema['RegistrationChange']);
    return route.fulfill({ status: 409, json: staleLeave });
  });
  await page.goto('/');
  await card(page, 'Север').getByRole('button', { name: 'Выписаться' }).tap();
  await page.getByRole('button', { name: 'Подтвердить выход' }).tap();
  await expect(page.getByRole('alert')).toContainText('Запись изменилась');
  await expect(card(page, 'Север').getByText('В составе', { exact: true })).toBeVisible();
  expect(sent).toEqual([left.registration.registrationId]);
});

for (const initial of ['WAITLIST', 'MAIN'] as const) {
  test(`requires new consent when a timed-out ${initial} exit becomes a booked seat`, async ({ page }) => {
    const { north } = await serveSchedule(page, { northJoined: true });
    const registrationId = north.myRegistration!.registrationId;
    north.bookingStatus = 'REQUESTED';
    north.confirmedSeats = null;
    north.actions.warnBeforeLeave = false;
    if (initial === 'WAITLIST') {
      north.myRegistration = { registrationId, status: 'WAITLIST', position: 1 };
      north.roster = { mainCount: 4, capacity: 4, waitingCount: 3, availableSeats: 0, canWaitlist: true };
      north.rosterVersion--;
      north.estimate = { gamePerPersonKopecks: 52500, minimumPerPersonKopecks: 102500 };
    }
    const requests: { key: string; query: Record<string, string> }[] = [];
    await page.route('**' + registrationPath + '?*', route => {
      const request = route.request();
      expect(request.method()).toBe('DELETE');
      requests.push({
        key: request.headers()['idempotency-key'],
        query: Object.fromEntries(new URL(request.url()).searchParams),
      });
      if (requests.length === 1) return route.abort('timedout');
      change(north, left as Schema['RegistrationChange']);
      return route.fulfill({ json: left });
    });
    await page.goto('/');
    await page.getByRole('button', { name: initial === 'WAITLIST' ? 'Выйти из резерва' : 'Выписаться' }).tap();
    const retry = page.getByRole('button', { name: 'Повторить запрос' });
    await expect(retry).toBeVisible();
    if (initial === 'WAITLIST') {
      await expect(page.getByText('Ориентировочно на человека · 525 ₽ за игру, минимум 1 025 ₽ за вечер')).toBeVisible();
      north.roster = gameExample.game.roster;
      north.rosterVersion++;
      north.estimate = gameExample.game.estimate;
    }
    north.myRegistration = { registrationId, status: 'MAIN', position: null };
    north.bookingStatus = 'CONFIRMED';
    north.confirmedSeats = 6;
    north.actions.warnBeforeLeave = true;
    await retry.tap();
    await expect(page.getByRole('alert')).toContainText('Запись изменилась');
    await expect(page.getByText('Ориентировочно на человека · 350 ₽ за игру, минимум 850 ₽ за вечер')).toBeVisible();
    await expect(retry).toHaveCount(0);
    await page.getByRole('button', { name: 'Выписаться' }).tap();
    await expect(page.getByText(/подтверждённое место может перейти/)).toBeVisible();
    expect(requests).toHaveLength(1);
    expect(requests[0].query).toEqual({ registrationId, expectedStatus: initial, expectedWarnBeforeLeave: 'false' });
    await page.getByRole('button', { name: 'Подтвердить выход' }).tap();
    await expect(page.getByText('У вас пока нет записей')).toBeVisible();
    expect(requests).toHaveLength(2);
    expect(requests[1].key).not.toBe(requests[0].key);
    expect(requests[1].query).toEqual({ registrationId, expectedStatus: 'MAIN', expectedWarnBeforeLeave: 'true' });
  });
}

for (const outcome of ['applied', 'unchanged', 'rejoined']) {
  test(`reconciles an interrupted DELETE when the registration is ${outcome}`, async ({ page }) => {
    const { north } = await serveSchedule(page, { northJoined: true });
    const keys: string[] = [];
    await page.route('**' + registrationPath + '?*', route => {
      keys.push(route.request().headers()['idempotency-key']);
      if (keys.length === 1) {
        if (outcome === 'applied') change(north, left as Schema['RegistrationChange']);
        if (outcome === 'rejoined') north.myRegistration!.registrationId = lastSeat.registration.registrationId;
        return route.abort('timedout');
      }
      change(north, left as Schema['RegistrationChange']);
      return route.fulfill({ json: left });
    });
    await page.goto('/');
    await page.getByRole('button', { name: 'Выписаться' }).tap();
    await page.getByRole('button', { name: 'Подтвердить выход' }).tap();
    const retry = page.getByRole('button', { name: 'Повторить запрос' });
    if (outcome === 'unchanged') await retry.tap();
    if (outcome === 'rejoined') {
      await expect(page.getByRole('alert')).toContainText('Запись изменилась');
      await expect(page.getByRole('button', { name: 'Выписаться' })).toBeVisible();
    } else {
      await expect(page.getByText('У вас пока нет записей')).toBeVisible();
    }
    await expect(retry).toHaveCount(0);
    expect(keys).toEqual(outcome === 'unchanged' ? [keys[0], keys[0]] : [keys[0]]);
  });
}

test('filters out a held last seat until the invitation is declined with no other waiters', async ({ page }) => {
  await page.clock.install({ time: monday });
  const { north } = await serveSchedule(page);
  north.roster = { mainCount: 5, capacity: 6, waitingCount: 1, availableSeats: 0, canWaitlist: true };
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const ticket = card(page, 'Север');
  await expect(ticket.getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
  await expect(ticket).toContainText('Есть резерв');
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await page.getByRole('button', { name: 'Есть места', exact: true }).tap();
  await expect(ticket).toHaveCount(0);

  north.roster = { ...north.roster, waitingCount: 0, availableSeats: 1, canWaitlist: false };
  north.rosterVersion++;
  await page.clock.runFor(15000);
  await expect(ticket.getByRole('button', { name: 'Записаться' })).toBeVisible();
  await expect(ticket).toContainText('Есть места');
});

test('filters open seats independently of my registration and excludes games in progress', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north, items } = await serveSchedule(page, { northJoined: true });
  north.roster = { mainCount: 4, capacity: 6, waitingCount: 0, availableSeats: 2, canWaitlist: false };
  const ongoing = structuredClone(north);
  ongoing.gameId = '00000000-0000-4000-8000-000000000013';
  ongoing.conditions.title = 'Игра уже идёт';
  ongoing.conditions.startsAt = monday.toISOString();
  ongoing.actions.canLeave = false;
  items.push(ongoing);
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const tickets = card(page, 'Север');
  await expect(tickets).toHaveCount(2);
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await page.getByRole('button', { name: 'Есть места', exact: true }).tap();
  await expect(tickets).toHaveCount(1);
  await expect(tickets).toContainText(north.conditions.title);
  const filters = page.getByRole('button', { name: 'Фильтры 1' });
  await filters.tap();
  await expect(page.getByRole('button', { name: 'Есть места', exact: true })).toBeHidden();
  await expect(tickets).toHaveCount(1);
  await filters.tap();
  await page.getByRole('button', { name: 'Я не записан' }).tap();
  await expect(tickets).toHaveCount(0);
});

test('allows leaving a declined game without offering signup on a failed refresh', async ({ page }) => {
  const { north } = await serveSchedule(page, { northJoined: true });
  north.bookingStatus = 'DECLINED';
  north.confirmedSeats = null;
  north.actions.warnBeforeLeave = false;
  north.roster = { mainCount: 4, capacity: 6, waitingCount: 0, availableSeats: 0, canWaitlist: false };
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const available = page.getByRole('button', { name: 'Есть места' });
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await expect(page.getByRole('button', { name: 'Выписаться' })).toBeVisible();
  await available.tap();
  await expect(page.getByRole('article')).toHaveCount(0);
  await available.tap();
  await page.route('**/api/v1/games?*', route => route.fulfill({ status: 500, json: { code: 'INTERNAL_ERROR' } }));
  await page.route('**' + registrationPath + '?*', route => route.fulfill({ json: {
    ...left, bookingStatus: 'DECLINED', roster: { ...north.roster, mainCount: 3 }, message: 'Вы выписались',
  } }));
  await page.getByRole('button', { name: 'Выписаться' }).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить игры');
  await expect(page.getByRole('article')).toContainText('Отказ в брони');
  await expect(page.getByRole('article')).not.toContainText('Ориентировочно');
  await expect(page.getByRole('button', { name: /Записаться|Встать в резерв|Выписаться/ })).toHaveCount(0);
  await expect(page.getByRole('navigation')).toBeVisible();
});

test('explains SIGNUP_CLOSED and keeps the schedule available', async ({ page }) => {
  await serveSchedule(page);
  await page.route('**' + registrationPath, route => route.fulfill({ status: 409, json: {
    ...staleLeave, code: 'SIGNUP_CLOSED',
  } }));
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  await page.getByRole('button', { name: 'Записаться' }).tap();
  await expect(page.getByRole('alert')).toContainText('Запись закрыта');
  await expect(page.getByRole('navigation')).toBeVisible();
});

test('retries plain route errors locally but clears the schedule on membership failure', async ({ page }) => {
  const { north } = await serveSchedule(page, { northJoined: true });
  await page.route('**/api/v1/me/games', route => route.fulfill({ status: 404, body: '404 page not found' }), { times: 1 });
  await page.goto('/');
  await expect(page.getByRole('alert')).toContainText('Не удалось загрузить игры');
  await expect(page.getByRole('navigation')).toBeVisible();
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await page.route('**' + northPath, route => route.fulfill({ status: 404, body: '404 page not found' }), { times: 1 });
  await page.getByRole('button', { name: north.conditions.title }).tap();
  await expect(page.getByRole('alert')).toContainText('Не удалось обновить карточку игры');
  await page.route('**' + northPath, route => route.fulfill({ status: 503, json: { code: 'MEMBERSHIP_UNAVAILABLE' } }));
  await page.getByRole('button', { name: 'Повторить' }).tap();
  await expect(page.getByRole('alert')).toContainText('проверить членство');
  await expect(page.getByRole('navigation')).toHaveCount(0);
  await expect(page.getByText(north.teamName)).toHaveCount(0);
});

test('refreshes only the cancelled game when two games of one team are on the same day', async ({ page }) => {
  await page.clock.install({ time: monday });
  await page.clock.pauseAt(new Date(monday.getTime() + 1000));
  const { north, items, detail } = await serveSchedule(page, { northJoined: true });
  const neighbor = structuredClone(north);
  neighbor.gameId = '00000000-0000-4000-8000-000000000013';
  neighbor.conditions.title = 'Вечерняя игра';
  neighbor.conditions.startsAt = '2026-12-22T18:00:00Z';
  items.unshift(neighbor);
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  await expect(page.getByRole('article')).toHaveCount(2);
  await page.getByRole('button', { name: '60 секунд' }).tap();
  await expect(page.getByRole('heading', { name: 'Состав · 6/6' })).toBeVisible();

  Object.assign(north, {
    status: cancelled.game.status,
    cancellationReason: cancelled.game.cancellationReason,
    actions: cancelled.game.actions,
  });
  detail.lineup = null;
  detail.snapshot = cancelled.snapshot;
  detail.management = null;
  items.splice(items.indexOf(north), 1);
  await page.clock.runFor(15000);
  await expect(page.getByText('Игра отменена')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Выписаться' })).toHaveCount(0);
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(page.getByRole('article')).toHaveCount(1);
  await expect(page.getByRole('article')).toContainText('Вечерняя игра');
});

test('groups by the team calendar, resets filters and opens management for a captain outside the lineup', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north, other, items, detail } = await serveSchedule(page, { otherJoined: true });
  const next = structuredClone(north);
  next.gameId = '00000000-0000-4000-8000-000000000013';
  next.conditions.title = 'Игра на границе недели';
  next.conditions.startsAt = '2026-12-27T21:15:00Z';
  items.unshift(next);
  await page.route('**/api/v1/me', route => route.fulfill({ json: {
    ...me, teams: me.teams.map(team => ({ ...team, role: 'PLAYER', canManageTeam: false })),
  } }));
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  await expect(page.getByRole('heading', { name: 'Завтра · 22 декабря' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'понедельник, 28 декабря' })).toBeVisible();
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await page.getByRole('button', { name: 'Следующая неделя' }).tap();
  await expect(page.getByRole('article')).toHaveCount(1);
  await expect(page.getByRole('article')).toContainText(next.conditions.title);
  await page.getByRole('combobox', { name: 'Команда' }).selectOption(other.teamId);
  await page.getByRole('button', { name: 'Есть места', exact: true }).tap();
  await page.getByRole('button', { name: 'Я не записан' }).tap();
  await page.getByRole('button', { name: 'Сбросить фильтры' }).tap();
  await expect(page.getByRole('combobox', { name: 'Команда' })).toHaveValue('');
  await expect(page.getByRole('article')).toHaveCount(3);
  await page.getByRole('button', { name: 'Эта неделя' }).tap();
  await page.getByRole('button', { name: 'Я не записан' }).tap();
  await expect(page.getByRole('article')).toHaveCount(1);
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  await expect(page.getByText('Капитан · Дима')).toBeVisible();
  await expect(page.getByText('Бронь подтверждена', { exact: true })).toBeVisible();
  await expect(page.getByText('2 100 ₽ за команду · Минимальный заказ 500 ₽ с человека')).toBeVisible();
  const map = page.getByRole('link', { name: 'Маршрут' });
  const mapUrl = new URL((await map.getAttribute('href'))!);
  expect(mapUrl.searchParams.get('rtext')).toBe('~' + north.conditions.address);
  await expect(page.getByRole('link', { name: 'Страница организатора · example.org' })).toHaveAttribute('href', north.conditions.organizerUrl!);
  const manage = page.getByRole('button', { name: 'Управлять игрой' });
  await expect(manage).toBeVisible();
  expect((await manage.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
  const restricted: string[] = [];
  page.on('request', req => {
    if (/\/(settings|templates|manage\/games)(\?|$)/.test(req.url())) restricted.push(req.url());
  });
  const patches: unknown[] = [];
  await page.route('**/api/v1/teams/' + north.teamId + '/members*', route => {
    const id = new URL(route.request().url()).searchParams.get('gameId');
    return id === north.gameId
      ? route.fulfill({ json: { items: [north.captain] } })
      : route.fulfill({ status: 403, json: { code: 'ROLE_REQUIRED' } });
  });
  await page.route('**' + northPath, async route => {
    if (route.request().method() !== 'PATCH') return route.fallback();
    const body = route.request().postDataJSON();
    patches.push(body);
    expect(route.request().headers()['x-csrf-token']).toBe(csrfToken);
    north.conditions.title = body.fields.title;
    north.version++;
    await route.fulfill({ json: detail });
  });
  const version = north.version;
  await manage.tap();
  const dialog = page.getByRole('dialog', { name: 'Управление игрой' });
  await dialog.getByRole('button', { name: 'Условия, лимиты и капитан' }).tap();
  await expect(dialog.getByLabel('Название', { exact: true })).toHaveValue('60 секунд');
  await dialog.getByLabel('Название', { exact: true }).fill('Квиз для Севера');
  await dialog.getByRole('button', { name: 'Проверить изменения' }).tap();
  await expect(dialog).toContainText('22 дек');
  expect(patches).toHaveLength(0);
  await dialog.getByRole('button', { name: 'Подтвердить изменения' }).tap();
  await expect(dialog).toHaveCount(0);
  expect(patches).toEqual([{ expectedVersion: version, confirmedStartsAt: north.conditions.startsAt, fields: { title: 'Квиз для Севера' } }]);
  await expect(card(page, 'Север')).toContainText('Квиз для Севера');
  await manage.tap();
  await dialog.getByRole('button', { name: 'Условия, лимиты и капитан' }).tap();
  await expect(dialog.getByLabel('Название', { exact: true })).toHaveValue('Квиз для Севера');
  await dialog.getByRole('button', { name: /К карточке игры/ }).tap();
  await page.getByRole('button', { name: 'К расписанию' }).tap();
  await expect(card(page, 'Север')).toContainText('Квиз для Севера');
  expect(restricted).toEqual([]);
  expect(patches).toHaveLength(1);
});

test('refuses to open the editor when the game captain was replaced after opening the card', async ({ page }) => {
  await page.clock.setFixedTime(monday);
  const { north, detail } = await serveSchedule(page);
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  await card(page, 'Север').getByRole('button', { name: '60 секунд' }).tap();
  const manage = page.getByRole('button', { name: 'Управлять игрой' });
  await expect(manage).toBeVisible();
  north.actions.canManage = false;
  detail.management = null;
  await manage.tap();
  await expect(page.getByText(/Нет доступа/)).toBeVisible();
  await expect(page.getByRole('dialog')).toHaveCount(0);
});

test('preserves pending signup and its retry key across archive visits', async ({ page }) => {
  const { north } = await serveSchedule(page);
  const keys: string[] = [];
  let release!: () => void;
  const pending = new Promise<void>(resolve => { release = resolve; });
  await page.route('**' + registrationPath, async route => {
    keys.push(route.request().headers()['idempotency-key']);
    if (keys.length === 1) {
      await pending;
      return route.abort('timedout');
    }
    change(north, lastSeat as Schema['RegistrationChange']);
    return route.fulfill({ json: lastSeat });
  });
  const visitArchive = async () => {
    await page.getByRole('button', { name: 'Архив', exact: true }).tap();
    await expect(page.getByText('В архиве пока нет игр')).toBeVisible();
    await page.getByRole('button', { name: 'К расписанию' }).tap();
  };
  await page.goto('/');
  await nav(page, 'Все игры').tap();
  const ticket = card(page, 'Север');
  await ticket.getByRole('button', { name: 'Записаться' }).tap();
  await visitArchive();
  await expect(ticket.getByRole('button', { name: 'Отправляем…' })).toBeDisabled();
  release();
  const retry = ticket.getByRole('button', { name: 'Повторить запрос' });
  await expect(retry).toBeVisible();
  await visitArchive();
  await retry.tap();
  await expect(ticket.getByText('В составе', { exact: true })).toBeVisible();
  expect(keys[0]).toBeTruthy();
  expect(keys).toEqual([keys[0], keys[0]]);
});
