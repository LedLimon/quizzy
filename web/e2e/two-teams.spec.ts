import { randomUUID } from 'node:crypto';
import { expect } from '@playwright/test';
import type { Page, Response } from '@playwright/test';
import { callbackUpdate } from '../../tools/telegram-probe/scenario.mjs';
import type { Schema } from '../src/api/client';
import { test, north, bridges, yulia, petya, dima, bot as botUser } from './backend';
import { invite, login, membership, openApp, publish, setup, startPrivate, week } from './week';

test.use({ ignoreHTTPSErrors: true });
test.setTimeout(90_000);

function card(page: Page, team = north) {
  return page.getByRole('article').filter({ hasText: team.title }).filter({ hasText: '60 секунд' });
}

function tab(page: Page, name: string) {
  return page.getByRole('navigation', { name: 'Разделы' }).getByRole('button', { name }).tap();
}

async function replay(page: Page, response: Response) {
  expect(response.status()).toBe(200);
  const retry = await page.request.fetch(response.request());
  expect(retry.status()).toBe(200);
  expect(await retry.json()).toEqual(await response.json());
}

test('A01, A17, A18, A26 · три игры и одна отдельно, замена только удалённой публикации', async ({ backend, page }) => {
  const { bot, webhook, idle, url } = backend;
  const { id, title, type } = north;
  const chat = { id, title, type };
  const owner = north.players.at(-1)!;
  bot.setStatus(id, owner.id, 'creator');
  const a = await setup(backend, north, 10);
  const b = await setup(backend, bridges, 20);
  await startPrivate(backend, owner, 17);
  const beforeSetup = bot.calls.length;
  await webhook({ update_id: 22, message: { message_id: 22, chat, from: owner, text: '/setup' } });
  await idle();
  expect(bot.calls.slice(beforeSetup).filter(c => /^(send|edit)/.test(c.method))).toEqual([]);
  const { items } = await a.api<Schema['Members']>(a.path + '/members');
  expect(items.filter(m => m.role === 'ADMIN').map(m => m.displayName)).toEqual([north.admin.first_name]);
  expect(items.find(m => m.displayName === owner.first_name)?.role).toBe('PLAYER');
  const day = new Date(backend.startedAt.getTime() + 3 * 86400_000).toISOString().slice(0, 10);
  const game = (title: string, hour: number) => ({ title, startsAt: day + 'T' + hour + ':00:00+03:00', capacity: 6 });
  const [b1] = await publish(b, [game('Кино', 18)]);
  await idle();
  const before = await b.api(b1);
  const bridgesPost = bot.post(bridges.id);
  const start = bot.calls.length;
  const [a1, a2, a3] = await publish(a, [game('Музыка', 17), game('Кино', 18), game('Спорт', 19)]);
  await idle();
  const first = bot.post(id);
  const [a4] = await publish(a, [game('История', 20)]);
  await idle();
  const second = bot.post(id);
  const firstId = first.message.message_id;
  const secondId = second.message.message_id;
  expect(firstId).not.toBe(secondId);
  const records = async () => (await a.api<{ items: Schema['PublicationRecord'][] }>(a.path + '/publications')).items;
  const short = (path: string) => path.split('/').at(-1)!.replaceAll('-', '');
  const buttons = (messageId: number) => bot.post(id, messageId).buttons.flatMap(b => b.callback_data ?? []);
  const actions = (path: string) => ['j:' + short(path), 'l:' + short(path)];
  expect(buttons(firstId)).toEqual([a1, a2, a3].flatMap(actions));
  expect(buttons(secondId)).toEqual(actions(a4));
  const published = await records();
  expect(published).toHaveLength(2);
  const batch = published.find(p => p.delivery.messageId === firstId)!;
  expect(batch.gameIds.map(short)).toEqual([a1, a2, a3].map(short));
  expect(published.find(p => p.delivery.messageId === secondId)?.gameIds.map(short)).toEqual([short(a4)]);

  const detail = () => a.api<Schema['GameDetail']>(a2);
  const join = actions(a2)[0];
  await webhook(callbackUpdate(23, second.message, yulia, join));
  await idle();
  expect((await detail()).game.roster.mainCount).toBe(0);
  await webhook(callbackUpdate(24, first.message, yulia, join));
  await idle();
  expect(bot.post(id, firstId).text).toContain(yulia.first_name);
  await openApp(page, url, yulia, a.key);
  await page.getByRole('button', { name: 'Выписаться' }).tap();
  await expect(page.getByText('У вас пока нет записей')).toBeVisible();
  await idle();
  expect(bot.post(id, firstId).text).toEqual(first.text);
  await webhook(callbackUpdate(25, first.message, petya, join));
  await idle();
  const saved = await detail();
  expect(saved.lineup!.main.map(p => p.displayName)).toEqual([petya.first_name]);
  const { game: sibling } = await a.api<Schema['GameDetail']>(a1);
  await a.api(a1 + '/cancel', 'POST', { expectedVersion: sibling.version, reason: null });
  await idle();
  expect(buttons(firstId)).toEqual([a2, a3].flatMap(actions));
  expect(await detail()).toEqual(saved);

  const current = bot.post(id, firstId);
  bot.deletePost(current.message);
  const key = randomUUID();
  const repair = () => a.api(a.path + '/publications/' + batch.publicationId + '/repair', 'POST', undefined, undefined, key);
  const queued = await repair();
  await idle();
  expect(await repair()).toEqual(queued);
  const replacement = bot.post(id);
  expect(replacement.message.message_id).not.toBe(firstId);
  expect(replacement.text).toBe(current.text);
  expect(replacement.buttons).toEqual(current.buttons);
  await webhook(callbackUpdate(26, current.message, yulia, join));
  await idle();
  expect(await detail()).toEqual(saved);
  expect((await records()).find(p => p.publicationId === batch.publicationId)?.delivery)
    .toMatchObject({ status: 'DELIVERED', messageId: replacement.message.message_id });
  const writes = bot.calls.slice(start).filter(c => /^(edit|send)/.test(c.method));
  expect(writes.filter(c => c.method === 'sendRichMessage')).toHaveLength(3);
  expect(writes.every(c => c.body.chat_id === id && c.body.message_id !== secondId)).toBe(true);
  expect(bot.post(id, secondId)).toEqual(second);
  expect(bot.post(bridges.id)).toEqual(bridgesPost);
  expect(await b.api(b1)).toEqual(before);
  await Promise.all([a.close(), b.close()]);
});

for (const format of ['rich', 'text'] as const) {
  test.describe(format, () => {
    test.use({ format });

    test('последнее место через сообщение и Mini App', async ({ backend, browser, page }) => {
      const { bot, webhook, idle, url } = backend;
      const { a, b, a2, b1, b2 } = await test.step('Два чата, публикация и пять записей', () => week(backend));
      const detail = () => a.api<Schema['GameDetail']>(a2);
      const otherTeam = () => Promise.all([b.api<Schema['GameDetail']>(b1), b.api(b2), b.api(b.path + '/settings')]);
      const before = await otherTeam();
      const initial = await detail();
      const game = initial.game.gameId;
      expect(initial.game.roster).toEqual({ mainCount: 5, capacity: 6, waitingCount: 0, availableSeats: 1, canWaitlist: false });
      expect(initial.game.estimate).toEqual({ gamePerPersonKopecks: 42000, minimumPerPersonKopecks: 92000 });
      expect(before[0].game.gameId).not.toBe(game);
      expect(before[0]).toMatchObject({ game: {
        teamId: b.teamId, captain: { displayName: 'Таня' }, conditions: initial.game.conditions,
        roster: { mainCount: 1, capacity: 8, waitingCount: 0, availableSeats: 7, canWaitlist: false },
      } });
      const post = bot.post(north.id);
      const otherPost = bot.post(bridges.id);
      expect(post.text).toContain('5/6');
      expect(post.text).not.toContain('Кино');
      expect(otherPost.text).toContain('1/8');
      expect(otherPost.text).not.toContain('Свояк');
      expect(post.key).not.toBe(otherPost.key);
      for (const { message, buttons, text } of [post, otherPost]) {
        expect(text).not.toMatch(/до брони|пора бронировать|минимум для брони/i);
        expect(!!message.rich_message).toBe(format === 'rich');
        expect(!!message.reply_markup).toBe(format === 'text');
        expect(buttons.filter(b => b.callback_data)).toHaveLength(4);
      }
      const start = bot.calls.length;
      const registration = '/api/v1' + a2 + '/registrations/me';
      const button = post.buttons.find(b => b.callback_data === 'j:' + game.replaceAll('-', ''));
      expect(button).toBeDefined();
      const update = callbackUpdate(30, post.message, yulia, button!.callback_data);
      const answers = () => bot.calls.filter(c => c.method === 'answerCallbackQuery' &&
        c.body.callback_query_id === update.callback_query.id).map(c => c.body.text);
      const callback = await browser.newPage();
      const captain = await browser.newPage();
      await openApp(captain, url, dima, post.key);
      await expect(captain.getByRole('article')).toHaveCount(2);
      await expect(card(captain).getByText('В составе', { exact: true })).toBeVisible();
      await expect(card(captain, bridges).getByText('В составе', { exact: true })).toBeVisible();
      await expect(captain.getByText(/пересечение по времени/i)).toHaveCount(0);
      await openApp(page, url, petya, post.key);
      await tab(page, 'Все игры');
      const join = card(page).getByRole('button', { name: 'Записаться' });
      await expect(join).toBeVisible();

      const joined = await test.step('Два конкурирующих запроса удерживаются на строке A2', async () => {
        const [response] = await Promise.all([
          page.waitForResponse(r => r.url() === url + registration && r.request().method() === 'PUT'),
          backend.race(game, () => Promise.all([webhook(update), join.tap()])),
        ]);
        await idle();
        await replay(page, response);
        return (await response.json() as Schema['RegistrationChange']).registration;
      });

      const appWon = joined.status === 'MAIN';
      const winner = appWon ? page : callback;
      const reserve = appWon ? callback : page;
      const promoted = appWon ? yulia : petya;
      const leaving = appWon ? petya : yulia;
      const raceResult = await detail();
      const first = raceResult.lineup!.waitlist[0];
      const original = answers()[0];
      await test.step('Один победитель и первый в резерве, повтор callback', async () => {
        expect(joined).toMatchObject(appWon ? { position: null } : { status: 'WAITLIST', position: 1 });
        expect(raceResult.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 1, availableSeats: 0, canWaitlist: true });
        expect(raceResult.game.estimate).toEqual({ gamePerPersonKopecks: 35000, minimumPerPersonKopecks: 85000 });
        expect(raceResult.game.rosterVersion).toBe(initial.game.rosterVersion + 2);
        expect(raceResult.lineup!.main.map(p => p.displayName)).toEqual([
          ...initial.lineup!.main.map(p => p.displayName), leaving.first_name,
        ]);
        expect(raceResult.lineup!.waitlist).toEqual([expect.objectContaining({ displayName: promoted.first_name })]);
        expect(answers()).toEqual([expect.stringContaining(appWon ? 'резерве №1' : 'место 6 из 6')]);
        await webhook(update);
        await idle();
        expect(answers()).toEqual([original, original]);
        for (const id of [31, 32]) {
          await webhook(callbackUpdate(id, post.message, yulia, button!.callback_data));
          await idle();
          const reply = bot.calls.find(c => c.method === 'answerCallbackQuery' && c.body.callback_query_id === String(id));
          expect(reply?.body.text).toContain(appWon ? 'уже в резерве №1' : 'уже в составе');
        }
        expect(await detail()).toEqual(raceResult);
        expect(bot.calls.slice(start).filter(c => c.method.startsWith('send'))).toHaveLength(0);
        expect(bot.post(north.id).text).toContain('Резерв · 1 · ' + promoted.first_name);
        await openApp(callback, url, yulia, post.key);
        await tab(page, 'Мои игры');
        await expect(card(winner).getByText('В составе')).toBeVisible();
        await expect(card(reserve).getByText('№1')).toBeVisible();
      });

      const exit = await test.step('Победитель выписывается в «Моих играх» при сбое правки', async () => {
        bot.failEdits();
        const [response] = await Promise.all([
          winner.waitForResponse(r => r.url().startsWith(url + registration + '?') && r.request().method() === 'DELETE'),
          card(winner).getByRole('button', { name: 'Выписаться' }).tap(),
        ]);
        await expect(winner.getByText('Место перешло первому из резерва')).toBeVisible();
        await expect(winner.getByText('У вас пока нет записей')).toBeVisible();
        await backend.pendingEdit(game);
        expect(bot.failures).toBeGreaterThan(0);
        expect(bot.post(north.id).text).toContain('Резерв · 1 · ' + promoted.first_name);
        await backend.restart();
        return response;
      });

      await test.step('После рестарта повторы не меняют состав или доставку', async () => {
        await replay(winner, exit);
        await webhook(update);
        await idle();
        expect(answers()).toEqual([original, original, original]);
        await backend.verifyPromotion(game);
        const result = await detail();
        expect(result.game.rosterVersion).toBe(raceResult.game.rosterVersion + 1);
        expect(result.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 0, availableSeats: 0, canWaitlist: true });
        expect(result.game.estimate).toEqual(raceResult.game.estimate);
        expect(result.lineup!.main.map(p => p.registrationId)).toEqual([
          ...initial.lineup!.main.map(p => p.registrationId), first.registrationId,
        ]);
        expect(result.lineup!.waitlist).toEqual([]);
        const messages = bot.calls.slice(start).filter(c => c.method.startsWith('send'));
        expect(messages).toHaveLength(1);
        expect(messages[0].body.chat_id).toBe(north.id);
        expect(messages[0].body.text).toContain('освободилось место');
        expect(messages[0].body.text.match(/tg:\/\/user\?id=\d+/g)).toEqual(['tg://user?id=' + promoted.id]);
        const final = bot.post(north.id);
        expect(final.message.message_id).toBe(post.message.message_id);
        expect(final.text).toContain('6/6');
        expect(final.text).toContain(promoted.first_name);
        expect(final.text).not.toContain(leaving.first_name);
        expect(final.text).not.toContain('Резерв · 1');
      });

      await test.step('Обе вкладки и выход Димы из A2', async () => {
        await tab(winner, 'Все игры');
        await expect(card(winner).getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
        await tab(winner, 'Мои игры');
        await expect(winner.getByText('У вас пока нет записей')).toBeVisible();
        await tab(reserve, 'Все игры');
        await expect(card(reserve).getByText('В составе')).toBeVisible();
        await tab(reserve, 'Мои игры');
        await expect(card(reserve).getByText('В составе')).toBeVisible();
        await card(captain).getByRole('button', { name: 'Выписаться' }).tap();
        await expect(card(captain)).toHaveCount(0);
        await expect(card(captain, bridges).getByText('В составе')).toBeVisible();
        await tab(captain, 'Все игры');
        await expect(card(captain).getByRole('button', { name: 'Записаться' })).toBeVisible();
      });

      await test.step('A06 · Дима переходит из резерва в A2 и выходит, запись и сообщение B1 сохраняются', async () => {
        await tab(winner, 'Все игры');
        await card(winner).getByRole('button', { name: 'Записаться' }).tap();
        await expect(card(winner).getByText('В составе', { exact: true })).toBeVisible();

        await captain.reload();
        await tab(captain, 'Все игры');
        await card(captain).getByRole('button', { name: 'Встать в резерв' }).tap();
        await tab(captain, 'Мои игры');
        await expect(captain.getByRole('article')).toHaveCount(2);
        await expect(card(captain).getByText('№1')).toBeVisible();
        await expect(card(captain, bridges).getByText('В составе', { exact: true })).toBeVisible();
        await expect(captain.getByText(/пересечение по времени/i)).toHaveCount(0);

        await card(winner).getByRole('button', { name: 'Выписаться' }).tap();
        await expect(card(winner).getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
        await captain.reload();
        await card(captain).getByRole('button', { name: initial.game.conditions.title, exact: true }).tap();
        await expect(card(captain).getByText('В составе', { exact: true })).toBeVisible();
        await expect(captain.getByText(/пересечение по времени/i)).toHaveCount(0);
        await expect(captain.getByRole('button', { name: 'Показать обе игры' })).toHaveCount(0);
        await card(captain).getByRole('button', { name: 'Выписаться' }).tap();
        await captain.getByRole('button', { name: 'К расписанию' }).tap();
        await expect(card(captain)).toHaveCount(0);
        await expect(card(captain, bridges).getByText('В составе', { exact: true })).toBeVisible();

        await idle();
        expect(bot.post(north.id).text).toContain('5/6');
        expect(await otherTeam()).toEqual(before);
        expect(bot.post(bridges.id)).toEqual(otherPost);
        const writes = bot.calls.slice(start).filter(c => /^(edit|send|pin|unpin)/.test(c.method));
        expect(writes.every(c => c.body.chat_id === north.id)).toBe(true);
        for (const source of [post, otherPost]) {
          const calls = bot.calls.filter(c => c.body.chat_id === source.message.chat.id);
          const posts = calls.filter(c => c.method === 'sendRichMessage' ||
            (c.method === 'sendMessage' && 'reply_markup' in c.body));
          const send = format === 'rich' ? 'sendRichMessage' : 'sendMessage';
          expect(posts.map(c => c.method)).toEqual([send]);
          expect(calls.filter(c => /^(un)?pin/.test(c.method))).toHaveLength(0);
          const edits = calls.filter(c => c.method === 'editMessageText');
          expect(edits.length).toBeGreaterThan(0);
          expect(edits.every(c => c.body.message_id === source.message.message_id)).toBe(true);
        }
      });
      await Promise.all([a.close(), b.close(), captain.close(), callback.close()]);
    });
  });
}

test('A05 · после выхода первого из трёх ожидающих место получает второй', async ({ backend }) => {
  const { a, b, a2 } = await week(backend);
  const detail = () => a.api<Schema['GameDetail']>(a2);
  const game = (await detail()).game.gameId.replaceAll('-', '');
  const { bot, webhook, idle } = backend;
  const start = bot.calls.length;
  let update = 40;
  async function press(user: typeof yulia, action: 'j' | 'l') {
    const { message, buttons } = bot.post(north.id);
    const button = buttons.find(b => b.callback_data === action + ':' + game);
    expect(button).toBeDefined();
    await webhook(callbackUpdate(update++, message, user, button!.callback_data));
    await idle();
  }
  const [main, first, second, third] = north.players.slice(-4);
  for (const user of [main, first, second, third]) await press(user, 'j');
  expect((await detail()).lineup!.waitlist.map(p => p.displayName)).toEqual([
    first.first_name, second.first_name, third.first_name,
  ]);
  await press(first, 'l');
  await press(main, 'l');
  const { lineup } = await detail();
  expect(lineup!.main.at(-1)?.displayName).toBe(second.first_name);
  expect(lineup!.waitlist.map(p => p.displayName)).toEqual([third.first_name]);
  const messages = bot.calls.slice(start).filter(c => c.method === 'sendMessage');
  expect(messages).toHaveLength(1);
  expect(messages[0].body.text).toContain('tg://user?id=' + second.id);
  await Promise.all([a.close(), b.close()]);
});

test('A07 · выход за 61, 60 и 59 минут, просроченное подтверждение и снятие капитаном', async ({ backend, page }) => {
  const { a, b, a2, b1 } = await week(backend);
  const { bot, webhook, idle } = backend;
  const before = await b.api(b1);
  const other = bot.post(bridges.id);
  const detail = () => a.api<Schema['GameDetail']>(a2);
  const { game } = await detail();
  await a.api(a2 + '/booking', 'PUT', { expectedVersion: game.version, status: 'CONFIRMED', confirmedSeats: 6 });
  const press = async (id: number, user: typeof dima, action: 'j' | 'l') => {
    const { message, buttons } = bot.post(north.id);
    const data = action + ':' + game.gameId.replaceAll('-', '');
    expect(buttons.some(b => b.callback_data === data)).toBe(true);
    await webhook(callbackUpdate(id, message, user, data));
    await idle();
    return bot.calls.find(c => c.method === 'answerCallbackQuery' && c.body.callback_query_id === String(id))!.body.text;
  };
  await backend.kickoff(game.gameId, 61);
  await idle();
  await openApp(page, backend.url, dima, a.key);
  const tap = (name: string) => card(page).getByRole('button', { name, exact: true }).tap();
  await tap('Выписаться');
  await tap('Подтвердить выход');
  await expect(card(page)).toHaveCount(0);
  await idle();
  expect(await press(80, north.players[2], 'l')).toContain('выписался');
  for (const [i, user] of [dima, north.players[2], petya, yulia, north.players[6]].entries()) {
    await press(81 + i, user, 'j');
  }
  await page.reload();
  await tap('Выписаться');
  const initial = await detail();
  expect(initial.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 2, availableSeats: 0, canWaitlist: true });
  await backend.kickoff(game.gameId, 60);
  const [rejected] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'DELETE' && r.url().includes(a2 + '/registrations/me?')),
    tap('Подтвердить выход'),
  ]);
  expect(rejected.status()).toBe(409);
  expect(await press(86, dima, 'l')).toContain('напиши капитану');
  expect((await detail()).lineup).toEqual(initial.lineup);
  expect(await press(87, north.players[6], 'l')).toContain('выписался');
  await backend.kickoff(game.gameId, 59);
  await page.reload();
  await expect(card(page).getByText(/выписаться.*капитан/i)).toBeVisible();
  expect(await press(88, dima, 'l')).toContain('напиши капитану');
  const me = initial.game.myRegistration!.registrationId;
  await a.api(a2 + '/registrations/' + me + '?reason=BY_REQUEST', 'DELETE');
  await idle();
  const offers = await a.api<Schema['SeatOffers']>(a2 + '/seat-offers');
  expect(offers.items).toEqual([expect.objectContaining({ registrationId: initial.lineup!.waitlist[0].registrationId })]);
  const joinLabel = () => bot.post(north.id).buttons.find(b => b.callback_data === 'j:' + game.gameId.replaceAll('-', ''))?.text;
  expect((await detail()).game.roster).toEqual({ mainCount: 5, capacity: 6, waitingCount: 1, availableSeats: 0, canWaitlist: true });
  expect(bot.post(north.id).text).toContain('Свободных мест · 0');
  expect(joinLabel()).toBe('В резерв');
  await page.reload();
  await tab(page, 'Все игры');
  await expect(card(page).getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
  await page.getByRole('button', { name: 'Фильтры' }).tap();
  await page.getByRole('button', { name: 'Есть места', exact: true }).tap();
  await expect(card(page)).toHaveCount(0);
  const offer = offers.items[0].offerId;
  const invitation = bot.invitation(north.id, offer);
  await webhook(callbackUpdate(89, invitation, yulia, 'a:' + offer.replaceAll('-', '')));
  await idle();
  expect(await press(90, yulia, 'l')).toContain('напиши капитану');
  expect((await detail()).lineup!.main.at(-1)).toEqual(initial.lineup!.waitlist[0]);
  expect(joinLabel()).toBe('В резерв');
  await page.reload();
  await expect(card(page)).toHaveCount(0);
  await tab(page, 'Все игры');
  await expect(card(page).getByRole('button', { name: 'Встать в резерв' })).toBeVisible();
  expect(bot.post(north.id).text).toContain('6/6');
  expect(bot.post(north.id).text).toContain(yulia.first_name);
  expect(bot.post(bridges.id)).toEqual(other);
  expect(await b.api(b1)).toEqual(before);
  await Promise.all([a.close(), b.close()]);
});

test('A25 · после выхода капитана игра и открытая задача переходят следующему в составе', async ({ backend }) => {
  const { a, b, a1, a2, b1 } = await week(backend);
  const before = await b.api(b1);
  const other = backend.bot.post(bridges.id);
  const { game, lineup } = await a.api<Schema['GameDetail']>(a2);
  const { items } = await a.api<Schema['Members']>(a.path + '/members');
  const adminId = items.find(m => m.role === 'ADMIN')!.memberId;
  const [task] = (await a.api<Schema['Tasks']>(a.path + '/tasks')).items.filter(t => t.gameId === game.gameId);
  expect(task).toMatchObject({ kind: 'BOOK_NOW', status: 'OPEN', assigneeId: game.captain!.memberId });
  await membership(backend, north, 95, dima, 'left');
  await a.api(a2, 'GET', undefined, 404);
  const next = await login(backend.url, north.players[2], a.key);
  const current = await next.api<Schema['GameDetail']>(a2);
  expect(current.game.captain?.memberId).toBe(lineup!.main[1].memberId);
  expect(current.game.actions.canManage).toBe(true);
  expect(current.lineup!.main).toEqual(lineup!.main.slice(1));
  const tasks = await next.api<Schema['Tasks']>(a.path + '/tasks');
  expect(tasks.items).toEqual([expect.objectContaining({
    taskId: task.taskId, kind: 'BOOK_NOW', status: 'OPEN', assigneeId: current.game.captain!.memberId,
  })]);
  expect((await next.api<Schema['GameDetail']>(a1)).game.actions.canManage).toBe(false);
  await next.api(a.path + '/members', 'GET', undefined, 403);
  const admin = await login(backend.url, north.admin, a.key);
  const vacant = await admin.api<Schema['GameDetail']>(a1);
  expect(vacant.game.captain).toBeNull();
  const allTasks = await admin.api<Schema['Tasks']>(a.path + '/tasks');
  expect(allTasks.items.filter(t => t.gameId === vacant.game.gameId)).toEqual([
    expect.objectContaining({ kind: 'NO_CAPTAIN', assigneeId: adminId, status: 'OPEN' }),
  ]);
  expect(backend.bot.post(north.id).text).toContain('Капитан ' + current.game.captain!.displayName);
  expect(backend.bot.post(bridges.id)).toEqual(other);
  expect(await b.api(b1)).toEqual(before);
  await Promise.all([a.close(), b.close(), next.close(), admin.close()]);
});

test('Права двух команд, передача задачи, уход администратора и восстановление публикации', async ({ backend, page, browser }) => {
  const { a, b, a2, b1 } = await week(backend);
  const { url, webhook, bot, idle } = backend;
  const before = await b.api(b1);
  const post = bot.post(bridges.id);
  const start = bot.calls.length;
  const guest = { guestName: 'Чужой гость' };
  await a.api(b1 + '/registrations', 'POST', guest, 403);
  await a.api(b1.replace(b.path, a.path) + '/registrations', 'POST', guest, 404);
  const julia = await login(url, yulia, a.key);
  await julia.api(b1, 'GET', undefined, 404);
  await julia.api(a2 + '/registrations', 'POST', guest, 403);

  const tap = (p: Page, name: string | RegExp) => p.getByRole('button', { name, exact: typeof name === 'string' }).tap();
  async function transfer(p: Page, captain: typeof yulia) {
    await tap(p, /Минимум для брони набран/);
    if (p === page) await tap(p, 'Условия');
    await tap(p, 'Условия, лимиты и капитан');
    await p.getByLabel('Капитан', { exact: true }).selectOption({ label: captain.first_name });
    await tap(p, 'Проверить изменения');
    await tap(p, 'Подтвердить изменения');
  }
  await openApp(page, url, dima, a.key);
  await tab(page, 'Все игры');
  await tap(page, 'Управление');
  await transfer(page, yulia);
  await expect(page.getByRole('dialog')).toContainText('Изменения сохранены');
  const assigned = await browser.newPage();
  await openApp(assigned, url, yulia, a.key);
  await tab(assigned, 'Все игры');
  await expect(assigned.getByRole('button', { name: /Настройки|^Управление$/ })).toHaveCount(0);
  await transfer(assigned, petya);
  await expect(assigned.getByRole('dialog')).toHaveCount(0);
  await expect(assigned.getByText('Капитан · Петя')).toBeVisible();
  await expect(assigned.getByRole('button', { name: 'Управлять игрой' })).toHaveCount(0);
  await julia.api(a2 + '/registrations', 'POST', guest, 403);
  await julia.api(a.path + '/tasks', 'GET', undefined, 403);
  const next = await browser.newPage();
  await openApp(next, url, petya, a.key);
  await tab(next, 'Все игры');
  await tap(next, /Минимум для брони набран/);
  await expect(next.getByRole('dialog')).toContainText('Капитан · Петя');
  await Promise.all([assigned.close(), next.close()]);

  const { id, title, type } = north;
  const chat = { id, title, type };
  const oldAdmin = await login(url, north.admin, a.key);
  await membership(backend, north, 50, north.admin, 'left');
  await oldAdmin.api(a2, 'GET', undefined, 404);
  await tap(page, '‹ Все игры');
  await tap(page, 'Настройки');
  await tap(page, 'Участники и роли');
  await expect(page.getByRole('dialog')).toContainText('вернуть управление через /setup');
  await expect(page.getByLabel('Роль · Юля')).toHaveCount(0);
  await tap(page, '‹ Настройки');
  await startPrivate(backend, yulia, 49);
  bot.setStatus(id, yulia.id, 'administrator');
  await webhook({ update_id: 51, message: { message_id: 51, chat, from: yulia, text: '/setup' } });
  await idle();
  await backend.verifyRecovery(a.teamId);
  const privateReplies = bot.messagesIn(yulia.id);
  expect(privateReplies).toHaveLength(2);
  expect(privateReplies[1].reply_markup?.inline_keyboard[0][0].url).toContain('?startapp=' + a.key);
  const recovered = await browser.newPage();
  await openApp(recovered, url, yulia, a.key);
  await tab(recovered, 'Все игры');
  await tap(recovered, 'Настройки');
  await tap(recovered, 'Участники и роли');
  await expect(recovered.getByLabel('Роль · Юля')).toHaveValue('ADMIN');
  await expect(recovered.getByLabel('Роль · Юля')).toBeDisabled();
  await expect(recovered.getByLabel('Роль · Петя')).toBeEnabled();

  const original = bot.post(id);
  await tap(page, '‹ Все игры');
  await tap(page, 'Настройки');
  await tap(page, 'Сообщения в чате');
  bot.deletePost(original.message);
  await membership(backend, north, 52, botUser, 'member');
  await tap(page, 'Проверить доставку');
  await expect(page.getByRole('dialog')).toContainText('Боту нужны права');
  await expect(page.getByRole('button', { name: 'Восстановить сообщение' })).toHaveCount(0);
  await membership(backend, north, 53, botUser, 'administrator');
  await tap(page, 'Проверить доставку');
  await tap(page, 'Восстановить сообщение');
  await expect(page.getByRole('dialog')).toContainText('Обновляем сообщение');
  await idle();
  await tap(page, 'Проверить доставку');
  await expect(page.getByRole('dialog')).toContainText('Сообщение в чате');
  const current = bot.post(id);
  expect(current.message.message_id).not.toBe(original.message.message_id);
  expect(current.text).toBe(original.text);
  const writes = bot.calls.slice(start).filter(c => /^(edit|send|pin|unpin)/.test(c.method));
  expect(writes.filter(c => c.body.chat_id !== id).map(c => [c.method, c.body.chat_id]))
    .toEqual([['sendMessage', yulia.id], ['sendMessage', yulia.id]]);
  expect(writes.filter(c => c.method === 'sendRichMessage')).toHaveLength(1);
  expect(writes.filter(c => /^(un)?pin/.test(c.method))).toHaveLength(0);
  expect(bot.post(bridges.id)).toEqual(post);
  expect(await b.api(b1)).toEqual(before);
  await Promise.all([a.close(), b.close(), oldAdmin.close(), julia.close(), recovered.close()]);
});

test('Расширение состава, два архива и поздняя замена из резерва после перезапуска', async ({ backend, page }) => {
  const { a, b, a2, b1, b2 } = await week(backend);
  const { bot, idle } = backend;
  const detail = () => a.api<Schema['GameDetail']>(a2);
  const { game } = await detail();
  const registration = game.myRegistration!;
  const leave = new URLSearchParams({
    registrationId: registration.registrationId, expectedStatus: registration.status,
    expectedWarnBeforeLeave: String(game.actions.warnBeforeLeave),
  });
  await a.api(a2 + '/registrations/me?' + leave, 'DELETE');
  await a.api(a2 + '/registrations/me', 'PUT');
  for (const user of [yulia, petya, ...north.players.slice(-2)]) {
    const actor = await login(backend.url, user, a.key);
    await actor.api(a2 + '/registrations/me', 'PUT');
    await actor.close();
  }
  await idle();
  const initial = await detail();
  expect(initial.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 3, availableSeats: 0, canWaitlist: true });
  const queue = initial.lineup!.waitlist;
  const start = bot.calls.length;
  const tap = (name: string) => page.getByRole('button', { name, exact: true }).tap();
  await openApp(page, backend.url, dima, a.key);
  await tab(page, 'Все игры');
  await tap('Управление');
  await page.getByRole('group', { name: 'Недели расписания' }).getByRole('button').nth(1).tap();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('article').filter({ hasText: '60 секунд' }).locator('.schedule-toggle').tap();
  await tap('Ещё');
  await dialog.getByRole('article').filter({ hasText: '60 секунд' }).getByRole('button', { name: 'Изменить', exact: true }).tap();
  const enabled = dialog.getByLabel('Вести резерв');
  await enabled.uncheck();
  await tap('Проверить изменения');
  await expect(dialog).toContainText('В резерве есть игроки');
  expect(await detail()).toEqual(initial);
  await enabled.check();
  await dialog.getByLabel('Лимит', { exact: true }).fill('8');
  await tap('Проверить изменения');
  await tap('Подтвердить изменения');
  await expect(dialog).toContainText('Изменения сохранены');
  await idle();
  const expanded = await detail();
  expect(expanded.lineup!.main).toEqual([...initial.lineup!.main, ...queue.slice(0, 2)]);
  expect(expanded.lineup!.waitlist).toEqual(queue.slice(2));
  const notices = bot.calls.slice(start).filter(c => c.method === 'sendMessage' && c.body.text.includes('освободилось место'));
  expect(notices).toHaveLength(2);
  for (const user of [petya, north.players.at(-2)!]) {
    expect(notices.some(c => c.body.chat_id === north.id && c.body.text.includes('tg://user?id=' + user.id))).toBe(true);
  }

  await a.api(a2 + '/registrations', 'POST', { guestName: 'Ира' });
  const lineup = (await detail()).lineup!;
  const result = { expectedVersion: 0, attendedRegistrationIds: [], score: 0, place: null, totalTeams: null };
  await a.api(a2 + '/result', 'PUT', result, 409);
  await backend.finish(game.gameId);
  for (const path of [b1, b2]) await backend.finish((await b.api<Schema['GameDetail']>(path)).game.gameId);
  await idle();
  expect(bot.post(north.id).text).not.toContain('60 секунд');
  expect(bot.post(north.id).text).toContain('Свояк');
  await backend.restart();
  await page.reload();
  await tap('Архив');
  await expect(card(page)).toHaveCount(1);
  await expect(card(page)).toContainText('Запись · В составе');
  await expect(card(page, bridges)).toBeVisible();
  await expect(page.getByRole('article', { name: 'Кино' })).toHaveCount(0);
  await tab(page, 'Все игры');
  await page.getByLabel('Команда', { exact: true }).selectOption(b.teamId);
  await expect(page.getByRole('article', { name: 'Кино' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Внести итоги' })).toHaveCount(0);
  await a.api(b1 + '/result', 'PUT', result, 403);
  const foreign = await b.api<Schema['GameDetail']>(b1);
  for (const invalid of [{ place: 0 }, { totalTeams: 0 }, { place: 3, totalTeams: 2 }, { totalTeams: 2.5 },
    { attendedRegistrationIds: [foreign.snapshot!.lineup.main[0].registrationId] }]) {
    await a.api(a2 + '/result', 'PUT', { ...result, ...invalid }, 422);
  }
  expect((await detail()).game.result).toBeNull();

  await tab(page, 'Мои игры');
  await tap('Внести итоги');
  await expect(page.getByRole('checkbox', { checked: true })).toHaveCount(8);
  await expect(page.getByRole('checkbox', { checked: false })).toHaveCount(2);
  await tap('К архиву');
  expect((await detail()).game.result).toBeNull();
  await tap('Внести итоги');
  await tap('Сохранить итоги');
  const outcome = page.getByRole('region', { name: 'Итоги игры' });
  await expect(outcome).toContainText('Явка · 8');
  expect((await detail()).game.result).toMatchObject({ version: 1, score: null, place: null, totalTeams: null });
  await a.api(a2 + '/result', 'PUT', result, 409);
  await backend.restart();
  await page.reload();
  await tap('Архив');
  await tap('Изменить итоги');
  await page.getByRole('checkbox', { name: 'Дима' }).uncheck();
  const place = page.getByLabel('Место', { exact: true });
  const teams = page.getByLabel('Всего команд', { exact: true });
  await place.fill('0');
  await teams.fill('0');
  await tap('Сохранить итоги');
  await expect(place).toHaveAttribute('aria-invalid', 'true');
  await expect(teams).toHaveAttribute('aria-invalid', 'true');
  await place.fill('3');
  await teams.fill('2,5');
  await tap('Сохранить итоги');
  await expect(teams).toHaveAttribute('aria-invalid', 'true');
  await teams.fill('2');
  await tap('Сохранить итоги');
  await expect(page.getByText('Место не может быть больше числа команд')).toBeVisible();
  await teams.fill('');
  await page.getByLabel('Баллы').fill('0');
  await tap('Сохранить итоги');
  await expect(outcome).toContainText('Баллы · 0');
  await expect(outcome).toContainText('Явка · 7');
  await expect(outcome).toContainText('3-е место');
  await tap('Изменить итоги');
  await page.getByRole('checkbox', { name: /Ира/ }).check();
  await page.getByLabel('Баллы').fill('48,5');
  await teams.fill('25');
  await tap('Сохранить итоги');
  await expect(outcome).toContainText('3-е место из 25');
  await backend.restart();
  await page.reload();
  await tap('Архив');
  for (const text of ['Баллы · 48,5', '3-е место из 25', 'Явка · 8', 'Не пришёл']) await expect(card(page)).toContainText(text);
  const saved = await detail();
  expect(saved.game.result?.version).toBe(3);
  expect(saved.snapshot!.lineup).toEqual(lineup);
  expect(saved.game.result!.attendedRegistrationIds.sort()).toEqual([
    ...lineup.main.filter(p => p.displayName !== dima.first_name), lineup.waitlist[1],
  ].map(p => p.registrationId).sort());

  await membership(backend, bridges, 60, dima, 'left');
  await a.api(b1, 'GET', undefined, 404);
  await page.reload();
  await tap('Архив');
  await expect(card(page)).toContainText('Не пришёл');
  await expect(card(page, bridges)).toHaveCount(0);
  expect(await b.api(b1)).toEqual(foreign);
  await Promise.all([a.close(), b.close()]);
});

test('A01, A19 · подключение кнопкой и назначение до первого входа только в одной команде', async ({ backend, page }) => {
  const { bot, webhook, idle, url } = backend;
  let update = 0;
  async function connect(team: typeof north, people: typeof north.players) {
    const { id, title, type, admin } = team;
    const welcome = await invite(backend, team, ++update);
    update++;
    const button = welcome.reply_markup!.inline_keyboard.flat()[0];
    expect(button.text).toBe('Подключить команду');
    await webhook(callbackUpdate(++update, welcome, admin, button.callback_data));
    await idle();
    const connected = bot.message(admin.id, welcome.message_id)!;
    expect(bot.messagesIn(id)).toHaveLength(0);
    const open = connected.reply_markup!.inline_keyboard[0][0];
    expect(open.text).toBe('Открыть Quizzy');
    const key = open.url!.match(/\?startapp=([\w-]+)/)?.[1];
    if (!key) throw new Error('В приветствии нет ссылки команды');
    // Members become known from Telegram without opening the Mini App.
    for (const user of people) {
      await webhook({ update_id: ++update, chat_member: {
        chat: { id, title, type }, date: Math.floor(Date.now() / 1000), from: admin,
        old_chat_member: { user, status: 'left' }, new_chat_member: { user, status: 'member' },
      } });
    }
    await idle();
    return key;
  }

  const key = await connect(north, [dima, yulia, petya, north.players[2]]);
  await connect(bridges, [dima]);
  await openApp(page, url, north.admin, key);
  const tap = (name: string) => page.getByRole('button', { name, exact: true }).tap();
  await tap('Назначить капитанов · Север');
  await tap('Выбрать всех');
  for (const user of [yulia, petya]) await page.getByRole('checkbox', { name: user.first_name }).uncheck();
  await tap('Проверить изменения · 2');
  await expect(page.getByRole('dialog')).toContainText('Станут капитанами · 2');
  await tap('Подтвердить');
  await expect(page.getByRole('dialog')).toContainText('Список капитанов сохранён');

  const first = await login(url, dima, key);
  try {
    const { teams } = await first.api<Schema['Me']>('/me');
    const a = teams.find(t => t.teamName === north.title)!;
    const b = teams.find(t => t.teamName === bridges.title)!;
    expect(a).toMatchObject({ role: 'CAPTAIN', canManageTeam: true });
    expect(b).toMatchObject({ role: 'PLAYER', canManageTeam: false });
    await first.api('/teams/' + b.teamId + '/members', 'GET', undefined, 403);
    const response = await page.request.get(url + '/api/v1/teams/' + a.teamId + '/members');
    expect(response.status()).toBe(200);
    const members: Schema['Members'] = await response.json();
    expect(members.items.filter(m => m.role === 'PLAYER').map(m => m.displayName).sort()).toEqual(['Петя', 'Юля']);
    expect(members.items.filter(m => m.role === 'CAPTAIN').map(m => m.displayName).sort())
      .toEqual([dima.first_name, north.players[2].first_name]);
  } finally {
    await first.close();
  }
});
