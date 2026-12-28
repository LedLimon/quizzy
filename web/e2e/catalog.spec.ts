import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
import catalogExample from '../../contracts/examples/catalog.json' with { type: 'json' };
import previewExample from '../../contracts/examples/preview.json' with { type: 'json' };
import detailExample from '../../contracts/examples/game.json' with { type: 'json' };
import draftsExample from '../../contracts/examples/import-draft.json' with { type: 'json' };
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

async function setup(page: Page) {
  await page.clock.setFixedTime(new Date('2026-12-22T06:00:00Z'));
  await mockTelegram(page);
  const preview = structuredClone(previewExample) as Schema['Preview'];
  const [existing, draft] = preview.games;
  const catalog = structuredClone(catalogExample) as Schema['Catalog'];
  const [already, base] = catalog.items;
  const source = (n: number, title: string, conditions: Partial<Schema['Conditions']> = {}): Schema['CatalogEvent'] => ({
    ...base, catalogEventId: id(n), favorite: false, conditions: { ...base.conditions, ...conditions, title, number: null },
  });
  catalog.items = [
    source(52, 'Кино', { address: null }),
    { ...source(53, 'Музыка', { organizer: 'Синтетика' }), favorite: true },
    source(54, 'Наука'),
    { ...source(55, 'Пропавшая игра'), status: 'CHECK_REQUIRED' },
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
    if (path === '/schedule/preview') return ok({
      ...preview, games: games.filter(g => g.status === 'PUBLISHED' ||
        (body.drafts as Schema['DraftVersion'][]).some(d => d.gameId === g.gameId)),
    });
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

test('фильтры, три игры из каталога, дубль, правка и общий выпуск с ручной игрой', async ({ page }) => {
  const { queries, writes, games } = await setup(page);
  await button(page, 'Найти игры').tap();
  await expect(dialog(page).getByRole('heading', { name: 'Найти игры' })).toBeVisible();
  await expect(dialog(page)).toContainText('Сайт не обновился');
  await expect(dialog(page)).toContainText('21 дек.');
  await expect(dialog(page)).toContainText('Карточка пропала из афиши');
  await expect(dialog(page)).toContainText('Заполните поля · адрес');
  await expect(dialog(page).getByRole('article').filter({ hasText: 'Уже выбранная игра' })).toContainText('Уже в расписании');
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  expect(queries[0].get('from')).toBe('2026-12-27T21:00:00.000Z');
  expect(queries[0].get('to')).toBe('2027-01-03T21:00:00.000Z');
  await field(page, 'Город').fill('Москва');
  await field(page, 'Дата с').fill('2026-12-29');
  await field(page, 'Дата по').fill('2026-12-30');
  await field(page, 'Лига').fill('Лига 1');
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
  await incomplete.getByRole('button', { name: 'Изменить' }).tap();
  await field(page, 'Адрес').fill('Ручной адрес, 10');
  await button(page, 'Сохранить черновик').tap();
  await button(page, /Создать вручную/).tap();
  await field(page, 'Название').fill(manual.fields.title);
  await field(page, 'Начало').fill('2026-12-30T20:00');
  await field(page, 'Площадка').fill(manual.fields.venue);
  await field(page, 'Адрес').fill(manual.fields.address);
  await button(page, 'Сохранить черновик').tap();
  await button(page, 'Предпросмотр · 4').tap();
  await expect(dialog(page).getByRole('heading', { name: 'Будущий закреп · Север' })).toBeVisible();
  await expect(dialog(page).getByRole('article')).toHaveCount(5);
  await expect(dialog(page)).toContainText('Ручной адрес, 10');
  await expect(dialog(page)).toContainText('Уже в расписании');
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
  await button(page, 'Найти игры').tap();
  await expect(dialog(page)).toContainText('Каталог недоступен');
  await button(page, /Создать вручную/).tap();
  await expect(field(page, 'Название')).toBeVisible();
  await button(page, '‹ Расписание').tap();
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
  await button(page, 'Найти игры').tap();
  await field(page, 'Выбрать «Наука»').check();
  await button(page, 'Добавить в черновики · 1').tap();
  await expect(button(page, 'Предпросмотр · 1')).toBeDisabled();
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
  await button(page, 'Найти игры').tap();
  await field(page, 'Выбрать «Наука»').check();
  await expect(join('Наука')).toHaveCount(0);
  await button(page, 'Добавить в черновики · 1').tap();
  await expect(dialog(page)).toContainText('Черновики выбраны');
  expect(writes).toHaveLength(2);
});

test('после ошибки 422 капитан видит свежие условия и может отклонить изменение', async ({ page }) => {
  const { writes, sourceTask } = await setup(page);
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

test('ручное обновление недоступно до сохранения решения и загрузки нового расписания', async ({ page }) => {
  const { games, sourceTask } = await setup(page);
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
  await expect(button(page, 'Найти игры')).toBeDisabled();
  await expect(button(page, '‹ Все игры')).toBeDisabled();
  finish();
  await expect(dialog(page)).toContainText('Изменение принято');
  await expect(refresh).toBeDisabled();
  release();
  await expect(refresh).toBeEnabled();
  const game = dialog(page).getByRole('article').filter({ hasText: games[0].conditions.title });
  await expect(game).toContainText('Тестовая улица, 2');
  await expect(dialog(page)).toContainText('Сохранено, обновляем закреп');
});

for (const decision of ['ACCEPT_SOURCE', 'REJECT_SOURCE'] as const) {
  test('сравнение условий и сохранение ручного лимита при ' + decision, async ({ page }) => {
    const { writes, games, sourceTask } = await setup(page);
    const address = games[0].conditions.address;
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
    await expect(game).toContainText(decision === 'ACCEPT_SOURCE' ? 'Тестовая улица, 2' : address!);
    await expect(game).toContainText('Состав 6/6');
    await expect(dialog(page)).toContainText(decision === 'ACCEPT_SOURCE' ? 'Сохранено, обновляем закреп' : 'Закреп в чате');
  });
}

test('при конфликте решения показывает новую разницу и запрашивает повторное подтверждение', async ({ page }) => {
  const { writes, sourceTask } = await setup(page);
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
