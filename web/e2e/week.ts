import { createHmac, randomUUID } from 'node:crypto';
import { expect, request } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { bot as botUser, bridges, dima, north } from './backend';
import type { Backend } from './backend';
import manual from '../../contracts/examples/manual-draft.json' with { type: 'json' };
import example from '../../contracts/examples/game.json' with { type: 'json' };

type User = typeof dima;

export async function membership(backend: Backend, team: typeof north, update_id: number, user: User,
  status: 'member' | 'administrator' | 'left') {
  const { id, title, type } = team;
  backend.bot.setStatus(id, user.id, status);
  await backend.webhook({ update_id, [user.is_bot ? 'my_chat_member' : 'chat_member']: {
    chat: { id, title, type }, date: Math.floor(Date.now() / 1000),
    new_chat_member: { user, status, can_pin_messages: false },
  } });
  await backend.idle();
}

function launch(user: User, key: string) {
  const fields = new URLSearchParams({
    auth_date: String(Math.floor(Date.now() / 1000)), query_id: randomUUID(),
    start_param: key, user: JSON.stringify(user),
  });
  const secret = createHmac('sha256', 'WebAppData').update('probe').digest();
  fields.sort();
  const check = Array.from(fields, ([k, v]) => k + '=' + v).join('\n');
  fields.set('hash', createHmac('sha256', secret).update(check).digest('hex'));
  return fields.toString();
}

export async function openApp(page: Page, url: string, user: User, key: string) {
  await page.addInitScript(initData => {
    window.Telegram = { WebApp: { initData, ready() {} } };
  }, launch(user, key));
  await page.goto(url);
  await expect(page.getByRole('heading', { name: 'Мои игры' })).toBeVisible();
}

export async function login(url: string, user: User, key: string) {
  const client = await request.newContext({ baseURL: url, ignoreHTTPSErrors: true, failOnStatusCode: true, maxRedirects: 0 });
  let token = '';
  async function api<T>(path: string, method = 'GET', data?: unknown, expected?: number | number[], key = randomUUID()): Promise<T> {
    const headers: Record<string, string> = { 'Idempotency-Key': key };
    if (token) headers['X-CSRF-Token'] = token;
    const response = await client.fetch('/api/v1' + path, { method, headers, data, failOnStatusCode: !expected });
    if (expected) expect([expected].flat(), method + ' ' + path).toContain(response.status());
    return response.json();
  }
  const auth = await api<Schema['Session']>('/auth/telegram', 'POST', { initData: launch(user, key) });
  token = auth.csrfToken;
  return { api, close: () => client.dispose() };
}

export async function startPrivate({ bot, webhook, idle }: Backend, user: User, update_id: number) {
  bot.privateChats.add(user.id);
  await webhook({ update_id, message: {
    message_id: update_id, chat: { id: user.id, type: 'private' }, from: user, text: '/start',
  } });
  await idle();
  const button = bot.messagesIn(user.id).at(-1)?.reply_markup?.inline_keyboard[0][0];
  expect(button?.url).toBe('https://t.me/quizzy_fixture_bot?startgroup&admin=manage_chat');
}

export async function invite(backend: Backend, team: typeof north, offset: number) {
  const { id, title, type, admin } = team;
  await startPrivate(backend, admin, offset);
  await backend.webhook({ update_id: offset + 1, my_chat_member: {
    chat: { id, title, type }, from: admin, date: Math.floor(Date.now() / 1000),
    old_chat_member: { user: botUser, status: 'left' },
    new_chat_member: { user: botUser, status: 'administrator', can_pin_messages: false },
  } });
  await backend.idle();
  expect(backend.bot.messagesIn(id)).toHaveLength(0);
  const welcome = backend.bot.messagesIn(admin.id).at(-1)!;
  expect(welcome.text).toContain(title);
  expect(welcome.reply_markup?.inline_keyboard.flat()).toMatchObject([
    { text: 'Подключить команду', callback_data: expect.any(String) },
  ]);
  return welcome;
}

export async function setup(backend: Backend, team: typeof north, offset: number) {
  const { url, bot, webhook, idle } = backend;
  const { id, title, type, admin } = team;
  const welcome = await invite(backend, team, offset - 2);
  const start = bot.calls.length;
  for (const update_id of [offset, offset + 1]) {
    await webhook({ update_id, message: {
      message_id: update_id, chat: { id, title, type }, from: admin, text: '/setup',
    } });
    await idle();
  }
  const replies = bot.calls.slice(start).filter(c => /^(send|edit|pin|unpin)/.test(c.method));
  expect(replies.map(c => c.method)).toEqual(['editMessageText', 'sendMessage']);
  expect(replies[0].body.message_id).toBe(welcome.message_id);
  expect(replies.map(c => c.body.chat_id)).toEqual([admin.id, admin.id]);
  expect(bot.messagesIn(id)).toHaveLength(0);
  const [key, repeated] = bot.messagesIn(admin.id).slice(-2).map(m => {
    const button = m.reply_markup?.inline_keyboard[0][0];
    expect(button?.text).toBe('Открыть Quizzy');
    return button?.url?.match(/\?startapp=([\w-]+)/)?.[1];
  });
  if (!key) throw new Error('Missing Mini App link in /setup reply');
  expect(repeated).toBe(key);
  const manager = await login(url, admin, key);
  const me = await manager.api<Schema['Me']>('/me');
  const teamId = me.suggestedTeamId!;
  const path = '/teams/' + teamId;
  const captain = await login(url, team.captain, key);
  for (const user of team.players) {
    const actor = await login(url, user, key);
    await actor.close();
  }
  const members = await manager.api<Schema['Members']>(path + '/members');
  expect(members.items).toHaveLength(team.players.length + 2);
  const member = members.items.find(m => m.displayName === team.captain.first_name)!;
  await manager.api(path + '/members/' + member.memberId, 'PATCH', {
    role: 'CAPTAIN', expectedVersion: member.version,
  });
  await manager.close();
  return { ...captain, key, teamId, path };
}

export async function publish(team: Awaited<ReturnType<typeof setup>>, games: Schema['GameFields'][]) {
  const drafts: Schema['DraftVersion'][] = [];
  for (const fields of games) {
    const { game } = await team.api<Schema['GameDetail']>(team.path + '/games', 'POST', {
      fields: { ...manual.fields, minToBook: 4, waitlistEnabled: true, ...fields }, joinCreator: false,
    });
    drafts.push({ gameId: game.gameId, expectedVersion: game.version });
  }
  const schedule = team.path + '/schedule/';
  const preview = await team.api<Schema['Preview']>(schedule + 'preview', 'POST', { drafts });
  for (const [i, fields] of games.entries()) {
    if (fields.bookingStatus === 'CONFIRMED') {
      expect(preview.games.find(g => g.gameId === drafts[i].gameId)).toMatchObject({
        bookingStatus: 'CONFIRMED', confirmedSeats: fields.confirmedSeats, roster: { capacity: fields.confirmedSeats },
      });
    }
  }
  const key = randomUUID();
  const send = () => team.api<Schema['Publication']>(schedule + 'publish', 'POST',
    { drafts, expectedPreviewVersion: preview.previewVersion }, undefined, key);
  const published = await send();
  expect(await send()).toEqual(published);
  return drafts.map(d => team.path + '/games/' + d.gameId);
}

export async function week(backend: Backend, anchor?: Date) {
  const a = await setup(backend, north, 10);
  const b = await setup(backend, bridges, 20);
  // Fix one future Moscow Monday for the entire run, inside the real 14-day window.
  const monday = new Date((anchor?.getTime() ?? Date.now()) + 3 * 3600_000);
  monday.setUTCDate(monday.getUTCDate() + 7 - (monday.getUTCDay() + 6) % 7);
  const date = (day: number, time = '19:30') =>
    new Date(monday.getTime() + day * 86400_000).toISOString().slice(0, 10) + 'T' + time + ':00+03:00';
  const price: Schema['Price'] = { unit: 'PER_PERSON', amountKopecks: 70000, extra: null, sourceText: null };
  const shared = { ...example.game.conditions, startsAt: date(1) } as Schema['GameFields'];
  const [a1, a2] = await publish(a, [
    { title: 'Свояк', startsAt: date(0), capacity: 8, price },
    { ...shared, capacity: 6 },
  ]);
  const [b1, b2] = await publish(b, [
    { ...shared, capacity: 8 },
    { title: 'Кино', startsAt: date(3, '20:00'), capacity: 7, price },
  ]);
  // The first post now comes from publication. Let both posts arrive
  // before signing up so each team exercises an edit of its own message.
  await backend.idle();
  await a.api(b1 + '/registrations/me', 'PUT');
  await a.api(a2 + '/registrations/me', 'PUT');
  for (const user of north.players.slice(2, 6)) {
    const actor = await login(backend.url, user, a.key);
    await actor.api(a2 + '/registrations/me', 'PUT');
    await actor.close();
  }
  await backend.idle();
  return { a, b, a1, a2, b1, b2 };
}
