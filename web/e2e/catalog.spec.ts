import { expect } from '@playwright/test';
import type { Page } from '@playwright/test';
import { bridges, dima, north, test } from './backend';
import { login, openApp, week } from './week';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
import catalogExample from '../../contracts/examples/catalog.json' with { type: 'json' };
import previewExample from '../../contracts/examples/preview.json' with { type: 'json' };
import detailExample from '../../contracts/examples/game.json' with { type: 'json' };
import draftsExample from '../../contracts/examples/import-draft.json' with { type: 'json' };
import prebookedImport from '../../contracts/examples/prebooked-import.json' with { type: 'json' };
import publication from '../../contracts/examples/published.json' with { type: 'json' };
import manual from '../../contracts/examples/manual-draft.json' with { type: 'json' };
import tasksExample from '../../contracts/examples/tasks.json' with { type: 'json' };
import conflict from '../../contracts/examples/conflict.json' with { type: 'json' };

const team = me.teams[0];
const root = '/api/v1/teams/' + team.teamId;
const id = (n: number) => '00000000-0000-4000-8000-' + String(n).padStart(12, '0');
const dialog = (page: Page) => page.getByRole('dialog');
const button = (page: Page, name: string | RegExp) => dialog(page).getByRole('button', { name });
const field = (page: Page, name: string) => dialog(page).getByLabel(name, { exact: true });

test.describe('Каталог через Go API и PostgreSQL', () => {
  test.use({ ignoreHTTPSErrors: true });
  test.setTimeout(90_000);

  test('пять игр из каталога и Jack Quiz по шаблону, повтор публикации и решение капитана', async ({ backend, browser, page }) => {
    const { bot, idle, catalog } = backend;
    const { a, b, a1, a2 } = await week(backend, backend.startedAt);
    const previous = () => Promise.all([a.api(a1), a.api(a2)]);
    const schedule = async () => (await a.api<Schema['ManagedGames']>(a.path + '/manage/games')).items;
    const before = await previous();
    const otherPost = bot.post(bridges.id);
    const original = bot.post(north.id);
    const start = bot.calls.length;
    const title = 'Открытая лига | Игра #5';
    const jack = 'Jack Quiz · Блиц №14';
    const modal = dialog(page);
    const tap = (name: string | RegExp) => button(page, name).tap();
    const cards = modal.getByRole('article');
    const selected = cards.filter({ hasText: title });

    await catalog('initial');
    await catalog('initial');
    // The catalog and both captains must agree on Monday even across midnight in Moscow.
    await page.clock.setFixedTime(backend.startedAt);
    await openApp(page, backend.url, dima, a.key);
    await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
    await page.getByRole('button', { name: 'Управление', exact: true }).tap();
    await tap('＋ Игра');
    await tap('Найти игры');
    await expect(cards).toHaveCount(5);
    await expect(cards.getByRole('img', { name: '60 секунд' })).toHaveCount(5);
    const monday = (await field(page, 'Дата с').inputValue()).split('.').reverse().join('-');
    const saturday = new Date(Date.parse(monday) + 5 * 86400_000).toISOString().slice(0, 10);
    for (const choice of await cards.getByRole('checkbox', { name: /^Выбрать/ }).all()) await choice.check();
    await selected.getByRole('checkbox', { name: 'Я тоже играю' }).check();
    await tap('Добавить в черновики · 5');
    await expect(modal).toContainText('Черновики добавлены · 5');
    await selected.locator('.schedule-toggle').tap();
    await selected.getByRole('button', { name: 'Изменить' }).tap();
    await expect(field(page, 'Лимит мест')).toHaveValue('8');
    await expect(modal.getByRole('group', { name: 'Иконка игры' })).toHaveCount(0);
    await field(page, 'Минимум для брони').fill('2');
    await field(page, 'Лимит мест').fill('2');
    await field(page, 'Вести резерв').check();
    await field(page, 'За два часа').check();
    await tap('Сохранить черновик');
    await tap('＋ Игра');
    await tap(/Создать вручную/);
    await field(page, 'Шаблон').selectOption({ label: 'Jack Quiz · Блиц' });
    await expect(button(page, 'Логотип Jack Quiz')).toHaveAttribute('aria-pressed', 'true');
    await tap('Микрофон');
    await expect(field(page, 'Время начала')).toHaveValue('19:30');
    await expect(field(page, 'Площадка')).toHaveValue('Токио-City');
    await expect(field(page, 'Стоимость, ₽')).toHaveValue('700');
    await field(page, 'Дата игры').fill(saturday.split('-').reverse().join('.'));
    await field(page, 'Номер').fill('14');
    await field(page, 'Выбрать площадку').selectOption({ label: 'ФаСоль · Невский проспект, 46' });
    await field(page, 'Стоимость, ₽').fill('750');
    await field(page, 'Лимит мест').fill('6');
    await tap('Сохранить черновик');
    await tap('Предпросмотр · 6');
    const previewPost = modal.getByRole('group', { name: 'Предпросмотр сообщения в Telegram' });
    await expect(previewPost.getByText('Записаться', { exact: true })).toHaveCount(6);
    await expect(previewPost.getByText('Выписаться', { exact: true })).toHaveCount(6);
    await expect(previewPost.getByRole('button')).toHaveCount(0);
    await expect(previewPost.locator('img[src*="club60"]')).toHaveCount(1);
    await expect(previewPost.locator('img[src*="microphone"]')).toHaveCount(1);
    await expect.poll(() => previewPost.locator('img').evaluateAll(imgs =>
      imgs.every(img => img instanceof HTMLImageElement && img.naturalWidth === 960))).toBe(true);
    expect(await previewPost.evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
    await expect(cards.filter({ hasText: 'К публикации' })).toHaveCount(6);
    await expect(cards).toHaveCount(6);
    await expect(selected).toContainText('Состав 1/2');
    const blitz = cards.filter({ hasText: jack });
    await expect(blitz.getByRole('heading')).toHaveText(jack);
    await expect(blitz).toContainText('ФаСоль · Невский проспект, 46');
    await expect(blitz).toContainText('750 ₽ с человека');
    await expect(blitz).toContainText('Состав 0/6');
    expect(bot.post(north.id)).toEqual(original);
    const [response] = await Promise.all([
      page.waitForResponse(backend.url + '/api/v1' + a.path + '/schedule/publish'),
      tap('Опубликовать 6 игр в «Север»'),
    ]);
    expect(response.status()).toBe(200);
    const pub: Schema['Publication'] = await response.json();
    expect(pub.gameIds).toHaveLength(6);
    expect(new Set(pub.gameIds).size).toBe(6);
    const retry = await page.request.fetch(response.request());
    expect(retry.status()).toBe(200);
    expect(await retry.json()).toEqual(pub);
    await expect(modal).toContainText('Запись открыта');
    await idle();
    expect(await previous()).toEqual(before);
    const published = await schedule();
    expect(published).toHaveLength(8);
    expect(published.every(g => g.status === 'PUBLISHED')).toBe(true);
    const post = bot.post(north.id);
    const artwork = post.message.rich_message!.blocks.flatMap(b => b.photo ? [b.photo.media] : []);
    expect(artwork).toEqual(['attach://club60_0', 'attach://microphone_5']);
    expect(post.buttons.filter(b => b.text === 'Записаться')).toHaveLength(6);
    expect(post.buttons.filter(b => b.text === 'Выписаться')).toHaveLength(6);
    expect(post.message.message_id).not.toBe(original.message.message_id);
    expect(bot.message(north.id, original.message.message_id)).toEqual(original.message);
    expect(post.text).toContain(jack);
    const manualGame = published.find(g => g.conditions.title === jack)!;
    expect(manualGame.conditions).toMatchObject({
      icon: 'microphone',
      organizer: 'Jack Quiz', series: 'Блиц', number: '14', venue: 'ФаСоль', address: 'Невский проспект, 46',
      price: { unit: 'PER_PERSON', amountKopecks: 75000 },
    });
    expect(Date.parse(manualGame.conditions.startsAt)).toBe(Date.parse(saturday + 'T19:30:00+03:00'));
    expect(manualGame.roster.capacity).toBe(6);
    // "60 секунд" is both an earlier game title and the organizer of the new games.
    // Check membership by game ID, and the displayed title next to its own actions.
    const blocks = post.message.rich_message!.blocks;
    expect(blocks.filter(b => b.text)).toHaveLength(pub.gameIds.length);
    for (const game of published) {
      const id = game.gameId.replaceAll('-', '');
      const row = blocks.findIndex(b => b.buttons?.some(button => button.callback_data === 'j:' + id));
      expect(row >= 0).toBe(pub.gameIds.includes(game.gameId));
      if (row < 0) continue;
      const parts = blocks[row - 1].text;
      expect(Array.isArray(parts) && parts[0]).toEqual({
        type: 'bold', text: expect.stringContaining(game.conditions.title),
      });
      expect(blocks[row].buttons?.map(b => b.callback_data)).toEqual(['j:' + id, 'l:' + id]);
    }
    expect(bot.calls.slice(start).filter(c => c.method === 'sendRichMessage')).toHaveLength(1);
    expect(bot.calls.slice(start).filter(c => c.method === 'editMessageText')).toHaveLength(0);
    expect(bot.post(bridges.id)).toEqual(otherPost);
    const list = () => a.api<Schema['Catalog']>(a.path + '/catalog');
    const items = (await list()).items;
    expect(items).toHaveLength(5);
    for (const item of items) expect(pub.gameIds).toContain(item.selectedGameId);
    const id = items.find(item => item.conditions.title === title)!.selectedGameId!;
    const detail = () => a.api<Schema['GameDetail']>(a.path + '/games/' + id);
    expect(new Set(items.map(item => item.selectedGameId)).size).toBe(5);
    expect(items.map(item => item.selectedGameId)).not.toContain(manualGame.gameId);

    const second = await browser.newPage();
    await second.clock.setFixedTime(backend.startedAt);
    await openApp(second, backend.url, bridges.captain, b.key);
    await second.getByRole('button', { name: 'Все игры', exact: true }).tap();
    await second.getByRole('button', { name: 'Управление', exact: true }).tap();
    await button(second, '＋ Игра').tap();
    await button(second, 'Найти игры').tap();
    await dialog(second).getByRole('article').filter({ hasText: title }).getByRole('checkbox').check();
    await button(second, 'Добавить в черновики · 1').tap();
    await dialog(second).getByRole('article').filter({ hasText: title }).locator('.schedule-toggle').tap();
    await dialog(second).getByRole('article').filter({ hasText: title }).getByRole('button', { name: 'Изменить' }).tap();
    await field(second, 'Минимум для брони').fill('1');
    await field(second, 'Лимит мест').fill('1');
    await field(second, 'Вести резерв').check();
    await button(second, 'Сохранить черновик').tap();
    await button(second, 'Предпросмотр · 1').tap();
    await expect(dialog(second)).toContainText('Новое сообщение · Мосты');
    expect(bot.post(bridges.id)).toEqual(otherPost);
    await button(second, 'Опубликовать 1 игру в «Мосты»').tap();
    await expect(dialog(second)).toContainText('Запись открыта');
    await idle();
    expect(bot.post(bridges.id).text).toContain(title);
    expect(bot.post(bridges.id).text).not.toContain('Jack Quiz');
    expect(bot.post(north.id)).toEqual(post);
    await second.close();

    const secondGames = (await b.api<Schema['ManagedGames']>(b.path + '/manage/games')).items;
    expect(secondGames).toHaveLength(3);
    const otherId = secondGames.find(g => g.conditions.title === title)!.gameId;
    expect(otherId).not.toBe(id);
    const otherPath = b.path + '/games/' + otherId;
    const otherDetail = () => b.api<Schema['GameDetail']>(otherPath);
    // The same person has a seat in North and waits in Bridges.
    await b.api(otherPath + '/registrations/me', 'PUT');
    await a.api(otherPath + '/registrations/me', 'PUT');
    const other = await otherDetail();
    expect(other.lineup!.waitlist.map(p => p.displayName)).toEqual([dima.first_name]);
    for (const user of north.players.slice(0, 2)) {
      const actor = await login(backend.url, user, a.key);
      await actor.api(a.path + '/games/' + id + '/registrations/me', 'PUT');
      await actor.close();
    }
    await idle();
    const initial = await detail();
    expect(initial.game.roster).toEqual({ mainCount: 2, capacity: 2, waitingCount: 1, availableSeats: 0, canWaitlist: true });
    expect(initial.lineup!.waitlist.map(p => p.displayName)).toEqual([north.players[1].first_name]);
    expect(await otherDetail()).toEqual(other);
    const confirmed = bot.post(bridges.id);
    const changeStart = bot.calls.length;
    await catalog('move');
    await catalog('move');
    await tap('Обновить расписание');
    await tap(/Ещё задачи/);
    await dialog(page).locator('.schedule-source summary').first().tap();
    await expect(modal).toContainText('Малый зал');
    await expect(button(page, 'Принять изменение')).toHaveCount(1);
    expect(await detail()).toEqual(initial);
    await tap('Отклонить изменение');
    await expect(modal).toContainText('Изменение отклонено');
    expect(await detail()).toEqual(initial);
    await catalog('revision');
    await catalog('revision');
    await tap('Обновить расписание');
    await dialog(page).locator('.schedule-source summary').first().tap();
    await expect(modal).toContainText('Большой зал');
    await expect(button(page, 'Принять изменение')).toHaveCount(1);
    expect(bot.calls.slice(changeStart).filter(c => c.method === 'editMessageText')).toEqual([]);
    await tap('Принять изменение');
    await expect(modal).toContainText('Изменение принято');
    await idle();
    await backend.verifySlots(id, initial.game.conditions.startsAt);
    const moved = await detail();
    expect(moved.lineup).toEqual(initial.lineup);
    expect(moved.game.roster).toEqual(initial.game.roster);
    expect(moved.management?.capacity).toBe(2);
    expect(moved.game.conditions.venue).toBe('Большой зал');
    expect(bot.message(north.id, original.message.message_id)).toEqual(original.message);
    expect(bot.post(north.id, post.message.message_id).text).toContain('Большой зал');
    expect(bot.calls.slice(changeStart).filter(c => c.method === 'editMessageText').map(c =>
      [c.body.chat_id, c.body.message_id])).toEqual([[north.id, post.message.message_id]]);
    expect(Date.parse(moved.game.conditions.startsAt) - Date.parse(initial.game.conditions.startsAt)).toBe(3600_000);
    const notices = bot.calls.slice(start).filter(c => c.method === 'sendMessage' && c.body.text.includes('Изменения в игре'));
    expect(notices).toHaveLength(1);
    expect(notices[0].body.chat_id).toBe(north.id);
    expect(notices[0].body.text).toContain('20:30');
    for (const user of [dima, ...north.players.slice(0, 2)]) {
      expect(notices[0].body.text).toContain('tg://user?id=' + user.id);
    }
    expect(notices[0].body.text).not.toContain('tg://user?id=' + bridges.captain.id);
    const accepted = await schedule();
    expect(accepted).toHaveLength(8);
    for (const scenario of ['empty', 'broken'] as const) {
      await catalog(scenario);
      const current = await list();
      expect(current.sources[0].status).toBe(scenario === 'empty' ? 'PARTIAL' : 'FAILED');
      const tasks = await a.api<Schema['Tasks']>(a.path + '/tasks');
      expect(tasks.items.filter(t => t.kind === 'SOURCE_MISSING')).toHaveLength(0);
      expect(current.items).toHaveLength(5);
      expect(await schedule()).toEqual(accepted);
      expect(await detail()).toEqual(moved);
      if (scenario === 'empty') {
        const warning = 'Афиша пуста. Сохранены предыдущие данные.';
        expect(current.sources[0].warnings).toContain(warning);
        await tap('＋ Игра');
        await tap('Найти игры');
        await expect(button(page, 'Уже в расписании')).toHaveCount(5);
        await expect(modal).not.toContainText(warning);
        await tap('‹ Расписание');
      }
    }
    // A failed import must keep the saved games visible and manual entry available.
    await tap('＋ Игра');
    await tap('Найти игры');
    await expect(button(page, 'Уже в расписании')).toHaveCount(5);
    await expect(modal).not.toContainText('Сайт не обновился');
    await tap(/Создать вручную/);
    await expect(field(page, 'Название')).toBeEditable();
    await tap('‹ Расписание');
    await catalog('missing');
    await tap('Обновить расписание');
    await tap(/Ещё задачи/);
    await dialog(page).locator('.schedule-source summary').first().tap();
    await expect(modal).toContainText('Карточка пропала из афиши');
    await expect(button(page, 'Принять изменение')).toHaveCount(0);
    expect(await detail()).toEqual(moved);
    expect(await schedule()).toEqual(accepted);
    expect(await previous()).toEqual(before);
    expect(await otherDetail()).toEqual(other);
    expect(bot.post(bridges.id)).toEqual(confirmed);
    await Promise.all([a.close(), b.close()]);
  });

  test('бронь из каталога с числом мест, без числа и набор без заявки', async ({ backend, page }) => {
    const { a, b } = await week(backend, backend.startedAt);
    try {
      await backend.catalog('initial');
      await page.clock.setFixedTime(backend.startedAt);
      await openApp(page, backend.url, dima, a.key);
      await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
      await page.getByRole('button', { name: 'Управление', exact: true }).tap();
      await button(page, '＋ Игра').tap();
      await button(page, 'Найти игры').tap();

      const card = (title: string) => dialog(page).getByRole('article').filter({ hasText: title });
      const cases = [
        { title: 'Открытая лига | Игра #5', confirmed: true, seats: 6, available: 6, joinCreator: false,
          summary: 'Бронь подтверждена · мест 6' },
        { title: 'Открытая лига | Игра #6', confirmed: true, seats: null, available: 7, joinCreator: true,
          summary: 'Бронь подтверждена · без фиксированного числа мест' },
        { title: 'Открытая лига | Игра #7', confirmed: false, seats: null, available: 8, joinCreator: false,
          summary: 'Заявка не подана' },
      ];
      for (const row of cases) {
        const event = card(row.title);
        await event.getByRole('checkbox', { name: /^Выбрать/ }).check();
        const booking = event.getByRole('checkbox', { name: 'Бронь подтверждена' });
        await expect(booking).not.toBeChecked();
        if (row.confirmed) await booking.check();
        if (row.joinCreator) await event.getByRole('checkbox', { name: 'Я тоже играю' }).check();
      }
      const seats = card(cases[0].title).getByLabel('Подтверждено мест');
      const add = button(page, 'Добавить в черновики · 3');
      await seats.fill('0');
      await expect(seats).toHaveAttribute('aria-invalid', 'true');
      await expect(add).toBeDisabled();
      await seats.fill('6');
      const writes: Schema['CreateDraft'][] = [];
      page.on('request', request => {
        if (request.method() === 'POST' && request.url() === backend.url + '/api/v1' + a.path + '/games') {
          writes.push(request.postDataJSON());
        }
      });
      await add.tap();
      await expect(dialog(page)).toContainText('Черновики добавлены · 3');
      expect(writes.map(({ fields, joinCreator }) => ({ fields, joinCreator }))).toEqual([
        { fields: { ...prebookedImport.fields, confirmedSeats: 6 }, joinCreator: false },
        { fields: prebookedImport.fields, joinCreator: prebookedImport.joinCreator },
        { fields: {}, joinCreator: false },
      ]);

      const imported = (await a.api<Schema['ManagedGames']>(a.path + '/manage/games')).items;
      for (const row of cases) {
        const game = imported.find(game => game.conditions.title === row.title)!;
        expect(game).toMatchObject({ bookingStatus: row.confirmed ? 'CONFIRMED' : 'NOT_REQUESTED', confirmedSeats: row.seats,
          minToBook: 4, roster: { capacity: row.seats ?? 8 } });
        const detail = await a.api<Schema['GameDetail']>(a.path + '/games/' + game.gameId);
        expect(detail.management).toMatchObject({ capacity: 8, prebooked: row.confirmed });
        await card(row.title).locator('.schedule-toggle').tap();
        await card(row.title).getByRole('button', { name: 'Изменить' }).tap();
        await expect(field(page, 'Бронь подтверждена')).toBeChecked({ checked: row.confirmed });
        await expect(field(page, 'Минимум для брони')).toHaveValue('4');
        await expect(field(page, 'Лимит мест')).toHaveValue('8');
        if (row.confirmed) await expect(field(page, 'Подтверждено мест')).toHaveValue(String(row.seats ?? ''));
        else await expect(field(page, 'Подтверждено мест')).toHaveCount(0);
        await field(page, 'Заметка').fill('Уточнили время сбора');
        await button(page, 'Сохранить черновик').tap();
      }
      await button(page, 'Предпросмотр · 3').tap();
      for (const row of cases) {
        await expect(card(row.title)).toContainText(row.summary);
        await expect(card(row.title)).toContainText('Доступно мест · ' + row.available);
      }
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });
});

async function setup(page: Page) {
  await page.clock.setFixedTime(new Date('2026-12-22T06:00:00Z'));
  await mockTelegram(page);
  const preview = structuredClone(previewExample) as Schema['Preview'];
  const [draft] = preview.games;
  const existing = structuredClone(detailExample.game) as Schema['Game'];
  const catalog = structuredClone(catalogExample) as Schema['Catalog'];
  const [already, base] = catalog.items;
  const source = (n: number, title: string, conditions: Partial<Schema['Conditions']> = {}): Schema['CatalogEvent'] => ({
    ...base, catalogEventId: id(n), favorite: false, conditions: { ...base.conditions, ...conditions, title, number: null },
  });
  catalog.items = [
    source(52, 'Кино', { address: null }),
    { ...source(53, 'Музыка', { organizer: 'Синтетика' }), favorite: true },
    source(54, 'Наука'),
    { ...source(55, 'Пропавшая игра'), status: 'CHECK_REQUIRED', warnings: ['Игра пропала из афиши.'] },
    { ...already, conditions: { ...already.conditions, title: 'Уже выбранная игра', startsAt: base.conditions.startsAt } },
  ];
  catalog.sources[1].status = 'FAILED';
  const sourceTask = structuredClone(tasksExample.items[0]) as Schema['Task'];
  sourceTask.message = 'Обновились условия игры';
  sourceTask.sourceChange!.changes = [
    { field: 'address', before: existing.conditions.address, after: 'Тестовая улица, 2', overridden: false },
    { field: 'capacity', before: '6', after: '8', overridden: true },
  ];
  const tasks: Schema['Task'][] = [sourceTask, {
    ...sourceTask, taskId: id(61), kind: 'SOURCE_MISSING', message: 'Источник не вернул игру',
    sourceChange: null, decisions: [],
  }];
  const games = [existing];
  const queries: URLSearchParams[] = [];
  const writes: { path: string; key: string; body: Record<string, unknown> }[] = [];
  const defaults = {
    minToBook: 4, capacity: 6, waitlistEnabled: true, deadlineMinutesBeforeStart: null,
    reminders: detailExample.management.reminders, showPrice: true, showAddress: true,
  };
  await page.route('**' + root + '/**', async route => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.slice(root.length);
    const method = req.method();
    const body = method === 'GET' ? {} : req.postDataJSON();
    if (method !== 'GET') {
      expect(req.headers()['x-csrf-token']).toBe(csrfToken);
      const key = req.headers()['idempotency-key'];
      expect(key).toBeTruthy();
      writes.push({ path, key, body });
    }
    const ok = (json: unknown, status = 200) => route.fulfill({ json, status });
    if (path === '/catalog') {
      queries.push(url.searchParams);
      return ok(catalog);
    }
    if (path === '/settings') return ok({
      city: 'Санкт-Петербург', timeZone: team.timeZone, defaults, providers: ['club60', 'findquiz'],
      favoriteOrganizers: [], favoriteLeagues: [], version: 1,
      pin: sourceTask.status === 'DONE' ? publication.pin : { ...publication.pin, status: 'DELIVERED' },
    });
    if (path === '/publications') return ok({ items: [{
      ...publication, publicationId: id(90), gameIds: [existing.gameId],
      delivery: sourceTask.status === 'DONE' ? publication.delivery : { ...publication.delivery, status: 'DELIVERED' },
    }] });
    if (path === '/tasks') return ok({ items: tasks });
    if (path === '/manage/games') return ok({ items: games });
    if (path === '/members') return ok({ items: [existing.captain] });
    if (path === '/templates') return ok({ items: [] });
    const detail = (game: Schema['Game']) => ({
      ...detailExample, game,
      management: { ...detailExample.management, capacity: game.roster.capacity, bookingDeadlineAt: null },
    });
    if (path === '/games') {
      const event = catalog.items.find(item => item.catalogEventId === body.catalogEventId);
      const game = {
        ...draft, gameId: id(70 + games.length),
        conditions: { ...(event?.conditions ?? draft.conditions), ...body.fields },
      };
      if (event) event.selectedGameId = game.gameId;
      games.push(game);
      return ok(detail(game), 201);
    }
    const game = games.find(g => path === '/games/' + g.gameId);
    if (game) {
      if (method === 'PATCH') {
        expect(body.expectedVersion).toBe(game.version);
        Object.assign(game.conditions, body.fields);
        game.version++;
      }
      return ok(detail(game));
    }
    if (path === '/schedule/preview') {
      const selected = games.filter(g => (body.drafts as Schema['DraftVersion'][]).some(d => d.gameId === g.gameId));
      const pinText = selected.map(g => g.conditions.title).join('\n');
      return ok({ ...preview, games: selected, pinText, pinSize: { ...preview.pinSize, used: pinText.length } });
    }
    if (path === '/schedule/publish') {
      for (const g of games) {
        if ((body.drafts as Schema['DraftVersion'][]).some(d => d.gameId === g.gameId)) g.status = 'PUBLISHED';
      }
      return ok({ ...publication, gameIds: games.filter(g => g !== existing).map(g => g.gameId) });
    }
    if (path === '/tasks/' + sourceTask.taskId + '/resolve') {
      expect(body.expectedVersion).toBe(sourceTask.version);
      if (body.decision === 'ACCEPT_SOURCE') {
        existing.conditions.address = sourceTask.sourceChange!.changes[0].after;
        existing.version++;
      }
      sourceTask.status = body.decision === 'ACCEPT_SOURCE' ? 'DONE' : 'DISMISSED';
      return ok(sourceTask);
    }
    return route.abort();
  });
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await page.getByRole('button', { name: 'Управление', exact: true }).tap();
  return { queries, writes, games, sourceTask, catalog };
}

test('пять прямых афиш Петербурга и поиск организатора по привычному названию', async ({ page }) => {
  const { catalog, queries, writes } = await setup(page);
  const names = ['60 секунд', 'Шейкер Квиз', 'Squiz', 'Эйнштейн Party', 'Лига Индиго'];
  catalog.sources = ['club60', 'shakerquiz', 'squiz', 'albertparty', 'ligaindigo']
    .map(provider => ({ ...catalog.sources[0], provider }));
  catalog.items.forEach((item, i) => { item.conditions.organizer = names[i]; });
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  const cards = dialog(page).getByRole('article');
  for (const name of names) await expect(cards.filter({ hasText: name })).toHaveCount(1);
  await expect(dialog(page).getByRole('heading', { name: 'Источники' })).toHaveCount(0);
  await expect(dialog(page)).not.toContainText('Последнее обновление');
  for (const [query, name] of [['сквиз', 'Squiz'], ['shaker', 'Шейкер Квиз'], ['Эйнштейн пати', 'Эйнштейн Party']]) {
    await field(page, 'Организатор').fill(query);
    await expect(cards).toHaveCount(1);
    await expect(cards).toContainText(name);
  }
  expect(queries).toHaveLength(1);
  expect(writes).toHaveLength(0);
});

test('фильтры серий и лиг показывают игры выбранного организатора', async ({ page }) => {
  const { catalog, queries } = await setup(page);
  Object.assign(catalog.items[1].conditions, { organizer: 'Синтетика', series: 'Хиты', league: 'Летняя лига' });
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await button(page, 'Варианты · Организатор').tap();
  await page.getByRole('option', { name: 'Синтетика' }).tap();
  await button(page, 'Варианты · Серия').tap();
  const menu = page.getByRole('listbox');
  await expect(menu.getByRole('option')).toHaveText(['Любая', 'Хиты']);
  await menu.getByRole('option', { name: 'Хиты' }).tap();
  await button(page, 'Варианты · Лига').tap();
  await expect(menu.getByRole('option')).toHaveText(['Любая', 'Летняя лига']);
  await menu.getByRole('option', { name: 'Летняя лига' }).tap();
  await expect(dialog(page).getByRole('article')).toHaveCount(1);
  await button(page, 'Варианты · Организатор').tap();
  await menu.getByRole('option', { name: 'Клуб', exact: true }).tap();
  await expect(field(page, 'Лига')).toHaveValue('');
  await expect(field(page, 'Серия')).toHaveValue('');
  await expect(dialog(page).getByRole('article')).toHaveCount(4);
  expect(queries).toHaveLength(1);
});

test('границы поиска и выбор другой лиги после сужения афиши', async ({ page }) => {
  const { catalog, queries } = await setup(page);
  catalog.items[0].conditions.league = 'Вечерняя лига';
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await field(page, 'Дата с').fill('32.12.2026');
  await button(page, 'Найти').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('с 22.12.2026 по 04.01.2027');
  expect(queries).toHaveLength(1);
  await field(page, 'Дата с').fill('28.12.2026');
  await button(page, 'Варианты · Лига').tap();
  await page.getByRole('option', { name: 'Лига 1' }).tap();
  catalog.items = [];
  await button(page, 'Найти').tap();
  await expect(dialog(page)).toContainText('По этим фильтрам игр нет.');
  await button(page, 'Варианты · Лига').tap();
  await page.getByRole('option', { name: 'Вечерняя лига' }).tap();
  await expect(field(page, 'Лига')).toHaveValue('Вечерняя лига');
});

test('частичная афиша позволяет выбрать проверенную игру и объясняет ошибку другой', async ({ page }) => {
  const { catalog, writes } = await setup(page);
  catalog.sources[0].status = 'PARTIAL';
  catalog.sources[0].warnings = ['missing start time'];
  const warning = 'Не удалось подтвердить цену игры.';
  catalog.items = [catalog.items[0], { ...catalog.items[1], status: 'CHECK_REQUIRED', warnings: [warning] }];
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  const blocked = dialog(page).getByRole('article').filter({ hasText: 'Музыка' });
  await expect(blocked).toContainText(warning);
  await expect(blocked).not.toContainText('пропала');
  await expect(blocked).toContainText('вручную');
  await expect(blocked.getByRole('checkbox')).toHaveCount(0);
  await expect(dialog(page)).not.toContainText('missing start time');
  await field(page, 'Выбрать «Кино»').check();
  await button(page, /Добавить в черновики/).tap();
  await expect.poll(() => writes.map(w => w.body.catalogEventId)).toEqual([id(52)]);
});

test('фильтры, три игры из каталога, дубль, правка и общий выпуск с ручной игрой', async ({ page }) => {
  const { queries, writes, games } = await setup(page);
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await expect(dialog(page).getByRole('heading', { name: 'Найти игры' })).toBeVisible();
  await expect(dialog(page)).toContainText('Игра пропала из афиши.');
  await expect(dialog(page).getByRole('link', { name: /Афиша Петербурга на FindQuiz/ })).toHaveCount(0);
  await expect(dialog(page).getByRole('article').first().getByRole('link')).toHaveAttribute('href', 'https://example.org/quiz/6');
  await expect(dialog(page)).toContainText('Заполните поля · адрес');
  await expect(dialog(page).getByRole('article').filter({ hasText: 'Уже выбранная игра' })).toContainText('Уже в расписании');
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  expect(queries[0].get('from')).toBe('2026-12-27T21:00:00.000Z');
  expect(queries[0].get('to')).toBe('2027-01-03T21:00:00.000Z');
  await button(page, 'Варианты · Город').tap();
  await page.getByRole('option', { name: 'Москва' }).tap();
  await expect(field(page, 'Дата с')).toHaveValue('28.12.2026');
  await expect(field(page, 'Дата по')).toHaveValue('03.01.2027');
  await button(page, 'Выбрать · Дата с').tap();
  const calendar = page.getByRole('dialog', { name: 'Дата с' });
  await expect(calendar.getByRole('button', { name: '21.12.2026' })).toBeDisabled();
  await calendar.getByRole('button', { name: '29.12.2026' }).tap();
  await field(page, 'Дата по').fill('30.12.2026');
  await field(page, 'Лига').tap();
  await page.getByRole('option', { name: 'Лига 1' }).tap();
  await field(page, 'Формат').selectOption('OFFLINE');
  await button(page, 'Найти').tap();
  await expect.poll(() => queries.length).toBe(2);
  expect(Object.fromEntries(queries[1])).toEqual({
    city: 'Москва', league: 'Лига 1', format: 'OFFLINE',
    from: '2026-12-28T21:00:00.000Z', to: '2026-12-30T21:00:00.000Z',
  });
  await field(page, 'Организатор').fill('Синтетика');
  await expect(dialog(page).getByRole('article')).toHaveCount(1);
  await field(page, 'Организатор').fill('');
  await field(page, 'Только избранное').check();
  await expect(dialog(page)).toContainText('серии, которые команда уже публиковала');
  await expect(dialog(page).getByRole('article')).toHaveCount(2);
  await field(page, 'Только избранное').uncheck();
  await expect(dialog(page).getByRole('article').first()).toContainText('Музыка');
  for (const title of ['Кино', 'Музыка', 'Наука']) {
    await dialog(page).getByRole('article').filter({ hasText: title }).getByRole('checkbox').check();
  }
  await button(page, 'Добавить в черновики · 3').tap();
  await expect(dialog(page)).toContainText('Черновики добавлены · 3');
  expect(writes.map(w => w.body)).toEqual([52, 53, 54].map(n => ({
    ...draftsExample, catalogEventId: id(n), fields: {},
  })));
  const incomplete = dialog(page).getByRole('article').filter({ hasText: 'Кино' });
  await expect(incomplete).toContainText('Заполните поля · адрес');
  await expect(button(page, 'Предпросмотр · 3')).toBeDisabled();
  await incomplete.locator('.schedule-toggle').tap();
  await incomplete.getByRole('button', { name: 'Изменить' }).tap();
  await field(page, 'Адрес').fill('Ручной адрес, 10');
  await button(page, 'Сохранить черновик').tap();
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  await field(page, 'Название').fill(manual.fields.title);
  await field(page, 'Начало').fill('30.12.2026 20:00');
  await field(page, 'Площадка').fill(manual.fields.venue);
  await field(page, 'Адрес').fill(manual.fields.address);
  await button(page, 'Сохранить черновик').tap();
  await button(page, 'Предпросмотр · 4').tap();
  await expect(dialog(page).getByRole('heading', { name: 'Новое сообщение · Север' })).toBeVisible();
  await expect(dialog(page).getByRole('article')).toHaveCount(4);
  await expect(dialog(page)).toContainText('Ручной адрес, 10');
  await expect(dialog(page)).not.toContainText('60 секунд №5');
  await button(page, 'Опубликовать 4 игры в «Север»').tap();
  await expect(dialog(page)).toContainText('Запись открыта');
  const drafts = games.slice(1).map(game => ({ gameId: game.gameId, expectedVersion: game.version }));
  const [previewWrite, publishWrite] = writes.slice(-2);
  expect(previewWrite.path).toBe('/schedule/preview');
  expect(previewWrite.body.drafts).toHaveLength(drafts.length);
  expect(previewWrite.body.drafts).toEqual(expect.arrayContaining(drafts));
  expect(publishWrite.path).toBe('/schedule/publish');
  expect(publishWrite.body).toEqual({
    drafts: previewWrite.body.drafts, expectedPreviewVersion: previewExample.previewVersion,
  });
});

test('после обрыва импорта продолжает подборку с тем же ключом и без повторного черновика', async ({ page }) => {
  const { writes } = await setup(page);
  let lostKey: string | undefined;
  await page.route('**' + root + '/games', route => {
    const req = route.request();
    if (req.method() === 'POST' && req.postDataJSON().catalogEventId === id(53) && !lostKey) {
      lostKey = req.headers()['idempotency-key'];
      return route.abort();
    }
    return route.fallback();
  });
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  for (const title of ['Кино', 'Музыка', 'Наука']) {
    await dialog(page).getByRole('article').filter({ hasText: title }).getByRole('checkbox').check();
  }
  await button(page, 'Добавить в черновики · 3').tap();
  await expect(button(page, 'Повторить запрос')).toBeVisible();
  expect(writes.map(w => w.body.catalogEventId)).toEqual([id(52)]);
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('Черновики добавлены · 3');
  expect(writes.map(w => w.body.catalogEventId)).toEqual([id(52), id(53), id(54)]);
  expect(writes[1].key).toBe(lostKey);
});

test('устаревший предпросмотр требует новой проверки, у отказа каталога есть ручной путь', async ({ page }) => {
  const { writes } = await setup(page);
  await page.route('**/catalog?*', r => r.fulfill({ status: 503, json: conflict }), { times: 1 });
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await expect(dialog(page)).toContainText('Каталог недоступен');
  await button(page, /Создать вручную/).tap();
  await expect(field(page, 'Название')).toBeVisible();
  await button(page, '‹ Расписание').tap();
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await dialog(page).getByRole('article').filter({ hasText: 'Наука' }).getByRole('checkbox').check();
  await button(page, 'Добавить в черновики · 1').tap();
  await button(page, 'Предпросмотр · 1').tap();
  await page.route('**/schedule/publish', r => r.fulfill({ status: 409, json: conflict }), { times: 1 });
  await button(page, /Опубликовать 1 игру/).tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Предпросмотр устарел');
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  await button(page, 'Предпросмотр · 1').tap();
  await expect(button(page, /Опубликовать 1 игру/)).toBeEnabled();
  expect(writes.filter(w => w.path === '/schedule/publish')).toHaveLength(0);
});

test('формат онлайн сохраняется у импортированной игры без формата и открывает предпросмотр', async ({ page }) => {
  const { catalog, writes } = await setup(page);
  Object.assign(catalog.items[2].conditions, { format: 'UNKNOWN', venue: null, address: null });
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await field(page, 'Выбрать «Наука»').check();
  await button(page, 'Добавить в черновики · 1').tap();
  await expect(button(page, 'Предпросмотр · 1')).toBeDisabled();
  await dialog(page).getByRole('article').filter({ hasText: 'Наука' }).locator('.schedule-toggle').tap();
  await dialog(page).getByRole('article').filter({ hasText: 'Наука' }).getByRole('button', { name: 'Изменить' }).tap();
  await field(page, 'Формат').selectOption('ONLINE');
  await field(page, 'Как подключиться').fill('В чате команды');
  await button(page, 'Сохранить черновик').tap();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.fields).toMatchObject({ format: 'ONLINE', instructions: 'В чате команды' });
  await button(page, 'Предпросмотр · 1').tap();
  await expect(dialog(page)).toContainText('Онлайн · В чате команды');
});

test('капитан выбирает участие отдельно для каждой новой игры, повторный выбор черновика не меняет состав', async ({ page }) => {
  const { writes } = await setup(page);
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  const join = (title: string) => dialog(page).getByRole('article').filter({ hasText: title })
    .getByRole('checkbox', { name: 'Я тоже играю' });
  for (const title of ['Музыка', 'Наука']) {
    await field(page, 'Выбрать «' + title + '»').check();
    await expect(join(title)).not.toBeChecked();
  }
  await join('Наука').check();
  await button(page, 'Добавить в черновики · 2').tap();
  await expect(dialog(page)).toContainText('Черновики добавлены · 2');
  expect(writes.map(w => [w.body.catalogEventId, w.body.joinCreator])).toEqual([[id(53), false], [id(54), true]]);
  await button(page, '＋ Игра').tap();
  await button(page, 'Найти игры').tap();
  await field(page, 'Выбрать «Наука»').check();
  await expect(join('Наука')).toHaveCount(0);
  await button(page, 'Добавить в черновики · 1').tap();
  await expect(dialog(page)).toContainText('Черновики выбраны');
  expect(writes).toHaveLength(2);
});

test('после ошибки 422 капитан видит свежие условия и может отклонить изменение', async ({ page }) => {
  const { writes, sourceTask } = await setup(page);
  await dialog(page).locator('.schedule-source summary').first().tap();
  await expect(dialog(page)).toContainText('Тестовая улица, 2');
  await page.route('**/tasks/' + sourceTask.taskId + '/resolve', route => {
    expect(route.request().postDataJSON().decision).toBe('ACCEPT_SOURCE');
    sourceTask.version++;
    sourceTask.sourceChange!.changes[0].after = 'Новая улица, 3';
    return route.fulfill({ json: { ...conflict, code: 'VALIDATION_ERROR' }, status: 422 });
  }, { times: 1 });
  await button(page, 'Принять изменение').tap();
  await expect(dialog(page).getByRole('alert')).toBeVisible();
  await expect(button(page, 'Повторить решение')).toHaveCount(0);
  await expect(dialog(page)).toContainText('Новая улица, 3');
  await button(page, 'Отклонить изменение').tap();
  await expect(dialog(page)).toContainText('Изменение отклонено');
  expect(writes.map(w => w.body)).toEqual([{ expectedVersion: sourceTask.version, decision: 'REJECT_SOURCE' }]);
});

async function openMessages(page: Page) {
  await button(page, '‹ Все игры').tap();
  await page.getByRole('button', { name: 'Настройки', exact: true }).tap();
  await button(page, 'Сообщения в чате').tap();
}

test('ручное обновление недоступно до сохранения решения и загрузки нового расписания', async ({ page }) => {
  const { games, sourceTask } = await setup(page);
  await dialog(page).locator('.schedule-source summary').first().tap();
  await expect(dialog(page)).toContainText('Тестовая улица, 2');
  let finish!: () => void;
  const decision = new Promise<void>(resolve => { finish = resolve; });
  await page.route('**/tasks/' + sourceTask.taskId + '/resolve', async route => {
    await decision;
    return route.fallback();
  });
  let release!: () => void;
  const reading = new Promise<void>(resolve => { release = resolve; });
  await page.route('**' + root + '/settings', async route => {
    await reading;
    return route.fallback();
  });
  const refresh = button(page, 'Обновить расписание');
  await button(page, 'Принять изменение').tap();
  await expect(refresh).toBeDisabled();
  await expect(button(page, '＋ Игра')).toBeDisabled();
  await expect(button(page, '‹ Все игры')).toBeDisabled();
  finish();
  await expect(dialog(page)).toContainText('Изменение принято');
  await expect(refresh).toBeDisabled();
  release();
  await expect(refresh).toBeEnabled();
  const game = dialog(page).getByRole('article').filter({ hasText: games[0].conditions.title });
  await game.locator('.schedule-toggle').tap();
  await button(page, /^Условия$/).tap();
  await expect(game).toContainText('Тестовая улица, 2');
  await openMessages(page);
  await expect(dialog(page)).toContainText('Обновляем сообщение');
});

for (const decision of ['ACCEPT_SOURCE', 'REJECT_SOURCE'] as const) {
  test('сравнение условий и сохранение ручного лимита при ' + decision, async ({ page }) => {
    const { writes, games, sourceTask } = await setup(page);
    const address = games[0].conditions.address;
    await button(page, /Ещё задачи/).tap();
    await dialog(page).locator('.schedule-source summary').last().tap();
    await dialog(page).locator('.schedule-source summary').first().tap();
    await expect(dialog(page)).toContainText('Карточка пропала из афиши');
    await expect(dialog(page)).toContainText('Было');
    await expect(dialog(page)).toContainText('Стало');
    await expect(dialog(page)).toContainText('Тестовая улица, 2');
    await expect(dialog(page)).toContainText('Ручное значение сохраняется');
    await button(page, decision === 'ACCEPT_SOURCE' ? 'Принять изменение' : 'Отклонить изменение').tap();
    await expect(dialog(page)).toContainText(decision === 'ACCEPT_SOURCE' ? 'Изменение принято' : 'Изменение отклонено');
    await expect(button(page, 'Принять изменение')).toHaveCount(0);
    expect(writes.map(({ path, body }) => ({ path, body }))).toEqual([{
      path: '/tasks/' + sourceTask.taskId + '/resolve', body: { expectedVersion: sourceTask.version, decision },
    }]);
    const game = dialog(page).getByRole('article').filter({ hasText: games[0].conditions.title });
    await game.locator('.schedule-toggle').tap();
    await button(page, /^Условия$/).tap();
    await expect(game).toContainText(decision === 'ACCEPT_SOURCE' ? 'Тестовая улица, 2' : address!);
    await expect(game).toContainText('6/6');
    await openMessages(page);
    await expect(dialog(page)).toContainText(decision === 'ACCEPT_SOURCE' ? 'Обновляем сообщение' : 'Сообщение в чате');
  });
}

test('при конфликте решения показывает новую разницу и запрашивает повторное подтверждение', async ({ page }) => {
  const { writes, sourceTask } = await setup(page);
  await dialog(page).locator('.schedule-source summary').first().tap();
  await expect(dialog(page)).toContainText('Тестовая улица, 2');
  await page.route('**/tasks/' + sourceTask.taskId + '/resolve', route => {
    expect(route.request().postDataJSON().expectedVersion).toBe(2);
    sourceTask.version = 3;
    sourceTask.sourceChange!.changes[0].after = 'Новая улица, 9';
    return route.fulfill({ json: conflict, status: 409 });
  }, { times: 1 });
  await button(page, 'Принять изменение').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Предложение источника устарело');
  await expect(dialog(page)).toContainText('Новая улица, 9');
  expect(writes).toHaveLength(0);
  await button(page, 'Принять изменение').tap();
  await expect(dialog(page)).toContainText('Изменение принято');
  expect(writes.map(w => w.body)).toEqual([{ expectedVersion: 3, decision: 'ACCEPT_SOURCE' }]);
});
