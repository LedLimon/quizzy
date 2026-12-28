import { expect } from '@playwright/test';
import type { Page, Response } from '@playwright/test';
import { callbackUpdate } from '../../tools/telegram-probe/scenario.mjs';
import type { Schema } from '../src/api/client';
import { test, north, bridges, yulia, petya, dima } from './backend';
import { openApp, week } from './week';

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

for (const format of ['rich', 'text'] as const) {
  test.describe(format, () => {
    test.use({ format });

    test('последнее место через закреп и Mini App', async ({ backend, browser, page }) => {
      const { bot, webhook, idle, url } = backend;
      const { a, b, a2, b1, b2 } = await test.step('Два чата, публикация и пять записей', () => week(backend));
      const detail = () => a.api<Schema['GameDetail']>(a2);
      const otherTeam = () => Promise.all([b.api<Schema['GameDetail']>(b1), b.api(b2), b.api(b.path + '/settings')]);
      const before = await otherTeam();
      const initial = await detail();
      const game = initial.game.gameId;
      expect(initial.game.roster).toEqual({ mainCount: 5, capacity: 6, waitingCount: 0 });
      expect(before[0].game.gameId).not.toBe(game);
      expect(before[0]).toMatchObject({ game: {
        teamId: b.teamId, captain: { displayName: 'Таня' }, conditions: initial.game.conditions,
        roster: { mainCount: 1, capacity: 8, waitingCount: 0 },
      } });
      const pin = bot.pin(north.id);
      const otherPin = bot.pin(bridges.id);
      expect(pin.text).toContain('5/6');
      expect(pin.text).not.toContain('Кино');
      expect(otherPin.text).toContain('1/8');
      expect(otherPin.text).not.toContain('Свояк');
      expect(pin.key).not.toBe(otherPin.key);
      for (const { message, buttons } of [pin, otherPin]) {
        expect(!!message.rich_message).toBe(format === 'rich');
        expect(!!message.reply_markup).toBe(format === 'text');
        expect(buttons.filter(b => b.callback_data)).toHaveLength(4);
      }
      const start = bot.calls.length;
      const registration = '/api/v1' + a2 + '/registrations/me';
      const button = pin.buttons.find(b => b.callback_data === 'j:' + game.replaceAll('-', ''));
      expect(button).toBeDefined();
      const update = callbackUpdate(30, pin.message, yulia, button!.callback_data);
      const answers = () => bot.calls.filter(c => c.method === 'answerCallbackQuery' &&
        c.body.callback_query_id === update.callback_query.id).map(c => c.body.text);
      const callback = await browser.newPage();
      const captain = await browser.newPage();
      await openApp(captain, url, dima, pin.key);
      await expect(captain.getByText('Пересечение по времени', { exact: true })).toHaveCount(2);
      await expect(card(captain, bridges)).toBeVisible();
      await openApp(page, url, petya, pin.key);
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
        expect(raceResult.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 1 });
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
          await webhook(callbackUpdate(id, pin.message, yulia, button!.callback_data));
          await idle();
          const reply = bot.calls.find(c => c.method === 'answerCallbackQuery' && c.body.callback_query_id === String(id));
          expect(reply?.body.text).toContain(appWon ? 'уже в резерве №1' : 'уже в составе');
        }
        expect(await detail()).toEqual(raceResult);
        expect(bot.calls.slice(start).filter(c => c.method.startsWith('send'))).toHaveLength(0);
        expect(bot.pin(north.id).text).toContain('Резерв · 1 · ' + promoted.first_name);
        await openApp(callback, url, yulia, pin.key);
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
        expect(bot.pin(north.id).text).toContain('Резерв · 1 · ' + promoted.first_name);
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
        expect(result.game.roster).toEqual({ mainCount: 6, capacity: 6, waitingCount: 0 });
        expect(result.lineup!.main.map(p => p.registrationId)).toEqual([
          ...initial.lineup!.main.map(p => p.registrationId), first.registrationId,
        ]);
        expect(result.lineup!.waitlist).toEqual([]);
        const messages = bot.calls.slice(start).filter(c => c.method.startsWith('send'));
        expect(messages).toHaveLength(1);
        expect(messages[0].body.chat_id).toBe(north.id);
        expect(messages[0].body.text).toContain('освободилось место');
        expect(messages[0].body.text.match(/tg:\/\/user\?id=\d+/g)).toEqual(['tg://user?id=' + promoted.id]);
        const final = bot.pin(north.id);
        expect(final.message.message_id).toBe(pin.message.message_id);
        expect(final.text).toContain('6/6');
        expect(final.text).toContain(promoted.first_name);
        expect(final.text).not.toContain(leaving.first_name);
        expect(final.text).not.toContain('Резерв · 1');
      });

      await test.step('Обе вкладки, выход Димы из A2 и неизменная команда «Мосты»', async () => {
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
        await expect(captain.getByText('Пересечение по времени', { exact: true })).toHaveCount(0);
        await tab(captain, 'Все игры');
        await expect(card(captain).getByRole('button', { name: 'Записаться' })).toBeVisible();
        await idle();
        expect(bot.pin(north.id).text).toContain('5/6');
        expect(await otherTeam()).toEqual(before);
        expect(bot.pin(bridges.id)).toEqual(otherPin);
        const writes = bot.calls.slice(start).filter(c => /^(edit|send|pin)/.test(c.method));
        expect(writes.every(c => c.body.chat_id === north.id)).toBe(true);
        for (const source of [pin, otherPin]) {
          const calls = bot.calls.filter(c => c.body.chat_id === source.message.chat.id);
          const posts = calls.filter(c => c.method === 'sendRichMessage' ||
            (c.method === 'sendMessage' && 'reply_markup' in c.body));
          expect(posts.map(c => c.method)).toEqual([format === 'rich' ? 'sendRichMessage' : 'sendMessage']);
          expect(calls.filter(c => c.method === 'pinChatMessage')).toHaveLength(1);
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
    const { message, buttons } = bot.pin(north.id);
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
