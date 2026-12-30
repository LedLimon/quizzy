import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { csrfToken, me, mockTelegram } from './telegram';
import example from '../../contracts/examples/legacy-preview.json' with { type: 'json' };
import selectedPreview from '../../contracts/examples/preview.json' with { type: 'json' };
import publish from '../../contracts/examples/publish.json' with { type: 'json' };
import published from '../../contracts/examples/published.json' with { type: 'json' };
import publications from '../../contracts/examples/publications.json' with { type: 'json' };
import legacyPublished from '../../contracts/examples/legacy-published.json' with { type: 'json' };
import manual from '../../contracts/examples/manual-draft.json' with { type: 'json' };
import prebooked from '../../contracts/examples/prebooked-manual.json' with { type: 'json' };
import detail from '../../contracts/examples/game.json' with { type: 'json' };
import conflict from '../../contracts/examples/conflict.json' with { type: 'json' };
import inactive from '../../contracts/examples/inactive-creator.json' with { type: 'json' };
import correction from '../../contracts/examples/clear-inactive-creator.json' with { type: 'json' };
import cancelled from '../../contracts/examples/cancelled-game.json' with { type: 'json' };

const team = me.teams[0];
const root = '/api/v1/teams/' + team.teamId;
const defaults = {
  minToBook: 4, capacity: 8, waitlistEnabled: true, deadlineMinutesBeforeStart: 60,
  reminders: detail.management.reminders, showPrice: true, showAddress: true,
};
const dialog = (page: Page) => page.getByRole('dialog');
const button = (page: Page, name: string | RegExp) => dialog(page).getByRole('button', { name });
const field = (page: Page, name: string) => dialog(page).getByLabel(name, { exact: true });

async function setup(page: Page) {
  await page.clock.setFixedTime(new Date('2026-12-22T06:00:00Z'));
  await mockTelegram(page);
  const preview = { ...structuredClone(selectedPreview), warnings: [] as string[] };
  const [draft] = preview.games;
  const existing = structuredClone(example.games[0]);
  const earlier = structuredClone(publications.items[1]);
  const schedule = [existing];
  let archived: Schema['GameDetail'] | undefined;
  const delivery = structuredClone(published.delivery);
  const settings = {
    city: 'Санкт-Петербург', timeZone: team.timeZone, defaults, providers: [], favoriteOrganizers: [],
    favoriteLeagues: [], version: 1, pin: { ...published.pin, status: 'DELIVERED', renderedRevision: 22 },
  };
  const writes: { path: string; key: string; body: unknown; method: string }[] = [];
  const ranges: URLSearchParams[] = [];
  await page.route('**/api/v1/games?view=archive*', route =>
    route.fulfill({ json: { items: archived ? [archived.game] : [], nextCursor: null } }));
  await page.route('**' + root + '/**', async route => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.slice(root.length);
    const method = req.method();
    if (method !== 'GET') {
      expect(req.headers()['x-csrf-token']).toBe(csrfToken);
      writes.push({ path, method, key: req.headers()['idempotency-key'], body: req.postDataJSON() });
    }
    const ok = (json: unknown, status = 200) => route.fulfill({ json, status });
    switch (path) {
      case '/settings': return ok(settings);
      case '/members': return ok({ items: [existing.captain, { memberId: me.userId, displayName: 'Алёна' }] });
      case '/templates': return ok({ items: [{
        key: 'films', version: 1, organizer: 'Клуб', series: 'Кино', league: null,
        captainId: me.userId, favorite: true, defaults: { ...defaults, capacity: 6, waitlistEnabled: false },
      }] });
      case '/manage/games':
        ranges.push(url.searchParams);
        return ok({ items: [...schedule.filter(game => game.gameId !== archived?.game.gameId), ...preview.games] });
      case '/publications':
        return ok({ items: draft.status === 'PUBLISHED' ? [{ ...published, delivery }, earlier] : [earlier] });
      case '/games': {
        const game = {
          ...draft, gameId: '00000000-0000-4000-8000-000000000019',
          conditions: { ...draft.conditions, ...manual.fields },
        };
        return ok({ ...detail, game }, 201);
      }
      case '/games/' + existing.gameId:
        if (method === 'PATCH') Object.assign(existing.conditions, req.postDataJSON().fields);
        return ok(archived ?? { ...detail, game: existing });
      case '/games/' + existing.gameId + '/cancel': {
        const { reason } = req.postDataJSON() as Schema['Cancel'];
        const archivedDetail = structuredClone(cancelled) as Schema['GameDetail'];
        archived = { ...archivedDetail, game: {
          ...archivedDetail.game, gameId: existing.gameId, teamId: team.teamId, teamName: team.teamName,
          conditions: existing.conditions as Schema['Game']['conditions'], version: existing.version + 1,
          cancellationReason: reason,
        } };
        return ok(archived);
      }
      case '/schedule/preview': return ok(preview);
      case '/schedule/publish':
        draft.status = 'PUBLISHED';
        return ok(published);
      case '/publications/' + published.publicationId + '/repair': return ok(published, 202);
      default: return route.abort();
    }
  });
  return { preview, existing, draft, writes, ranges, delivery, schedule, earlier };
}

async function open(page: Page) {
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await page.getByRole('button', { name: 'Управление', exact: true }).tap();
  await expect(button(page, '＋ Игра')).toBeEnabled();
}

const week = (page: Page, index: number) => dialog(page).getByRole('group', { name: 'Недели расписания' }).getByRole('button').nth(index);

async function more(page: Page) {
  await button(page, /60 секунд №5/).tap();
  await button(page, 'Ещё').tap();
}

async function selectDraft(page: Page) {
  await week(page, 1).tap();
  await dialog(page).getByRole('checkbox').check();
}

async function fits(page: Page) {
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
}

test('календарь с понедельника и 24 часа даже при американской локали', async ({ page }) => {
  const { writes } = await setup(page);
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  await field(page, 'Название').fill('Ночной квиз');
  await button(page, 'Выбрать · Начало').tap();
  const picker = page.getByRole('dialog', { name: 'Начало' });
  await expect(picker.locator('small')).toHaveText(['Пн', 'Вт', 'Ср', 'Чт', 'Пт', 'Сб', 'Вс']);
  await picker.getByRole('button', { name: 'Следующий месяц' }).tap();
  await picker.getByRole('button', { name: '01.01.2027' }).tap();
  await expect(picker.getByLabel('Часы').locator('option')).toHaveCount(24);
  await picker.getByLabel('Часы').selectOption('00');
  await picker.getByLabel('Минуты').selectOption('05');
  expect(await picker.evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  await picker.getByRole('button', { name: /Готово/ }).tap();
  await expect(field(page, 'Начало')).toHaveValue('01.01.2027 00:05');
  await expect(field(page, 'Срок подачи заявки')).toHaveValue('31.12.2026 23:05');
  await button(page, 'Выбрать · Окончание').tap();
  await page.keyboard.press('Escape');
  await expect(field(page, 'Окончание')).toHaveValue('');
  await field(page, 'Окончание').pressSequentially('010120270305');
  await expect(field(page, 'Окончание')).toHaveValue('01.01.2027 03:05');
  await field(page, 'Площадка').fill('Клуб');
  await field(page, 'Адрес').fill('ул. Мира, 1');
  await button(page, 'Варианты · Лига').tap();
  await page.getByRole('option', { name: 'Высшая лига' }).tap();
  await fits(page);
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes[0].body).toMatchObject({ fields: {
    league: 'Высшая лига', startsAt: '2026-12-31T21:05:00.000Z', endsAt: '2027-01-01T00:05:00.000Z',
  } });
});

test('организатор задаёт серии и лиги в ручной игре даже без посещения каталога', async ({ page }) => {
  const { writes } = await setup(page);
  await page.route('**/catalog', route => route.fulfill({ json: { sources: [], items: [
    { conditions: { organizer: 'Клуб', series: 'Наука', league: 'Осенняя' } },
    { conditions: { organizer: 'Другой клуб', series: 'Музыка', league: 'Вечерняя' } },
  ] } }));
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  const choose = async (label: string, name: string) => {
    await button(page, 'Варианты · ' + label).tap();
    await page.getByRole('listbox').getByRole('option', { name, exact: true }).tap();
  };
  await field(page, 'Шаблон').selectOption({ label: 'Квиз, плиз! · Большая игра · ТОП-ЛИГА' });
  await choose('Организатор', 'Jack Quiz');
  await expect(field(page, 'Серия')).toHaveValue('');
  await expect(field(page, 'Лига')).toHaveValue('');
  await button(page, 'Варианты · Серия').tap();
  const menu = page.getByRole('listbox');
  await expect(menu).not.toContainText('Большая игра');
  await menu.getByRole('option', { name: 'Блиц', exact: true }).tap();
  await button(page, 'Варианты · Лига').tap();
  await expect(menu.getByRole('option')).toHaveText(['Без лиги']);
  await menu.getByRole('option').tap();
  await choose('Организатор', 'Клуб');
  await button(page, 'Варианты · Серия').tap();
  await expect(menu).toContainText('Кино');
  await expect(menu).not.toContainText('Музыка');
  await menu.getByRole('option', { name: 'Наука' }).tap();
  await choose('Лига', 'Осенняя');
  await field(page, 'Название').fill('Новая игра клуба');
  await field(page, 'Дата игры').fill('27.12.2026');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes[0].body).toMatchObject({ fields: { organizer: 'Клуб', series: 'Наука', league: 'Осенняя' } });
});

test('первая игра из петербургского шаблона, смена серии и площадки', async ({ page }) => {
  const { writes } = await setup(page);
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  const select = field(page, 'Шаблон');
  await expect(select.locator('optgroup[label="Jack Quiz"] option')).toHaveCount(8);
  await select.selectOption({ label: 'Квиз, плиз! · Классика' });
  await expect(field(page, 'Площадка')).toHaveValue('Зодчий');
  await select.selectOption({ label: 'Jack Quiz · Визуальный Свояк' });
  await expect(button(page, 'Логотип Jack Quiz')).toHaveAttribute('aria-pressed', 'true');
  await button(page, 'Книги').tap();
  await expect(button(page, 'Книги')).toHaveAttribute('aria-pressed', 'true');
  await button(page, 'Логотип Jack Quiz').tap();
  await expect(field(page, 'Номер')).toHaveValue('');
  await expect(field(page, 'Дата игры')).toHaveValue('');
  await expect(field(page, 'Время начала')).toHaveValue('19:30');
  await expect(field(page, 'Стоимость, ₽')).toHaveValue('700');
  await expect(field(page, 'Лимит организатора')).toHaveValue('');
  await expect(field(page, 'Адрес')).toHaveValue('ул. Ломоносова, 16');
  await fits(page);
  await field(page, 'Выбрать площадку').selectOption({ label: 'ФаСоль · Невский проспект, 46' });
  await expect(field(page, 'Адрес')).toHaveValue('Невский проспект, 46');
  await field(page, 'Дата игры').fill('27.12.2026');
  await field(page, 'Номер').fill('50');
  await expect(field(page, 'Название')).toHaveValue('Jack Quiz · Визуальный Свояк №50');
  await field(page, 'Минимум для брони').fill('3');
  await field(page, 'Лимит мест').fill('6');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes).toHaveLength(1);
  expect(writes[0].body).not.toHaveProperty('templateKey');
  expect(writes[0].body).toMatchObject({ joinCreator: false, fields: {
    organizer: 'Jack Quiz', series: 'Визуальный Свояк', number: '50', venue: 'ФаСоль',
    startsAt: '2026-12-27T16:30:00.000Z', bookingDeadlineAt: '2026-12-27T15:30:00.000Z',
    capacity: 6, minToBook: 3, organizerUrl: null, icon: null,
  } });
});

test('«Квиз, плиз!» меняет лигу, время и стоимость без потери даты выпуска', async ({ page }) => {
  const { writes } = await setup(page);
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  const select = field(page, 'Шаблон');
  await expect(select.locator('optgroup[label^="Квиз, плиз!"]')).toHaveCount(6);
  await select.selectOption({ label: 'Квиз, плиз! · Большая игра · ТОП-ЛИГА' });
  await expect(field(page, 'Лига')).toHaveValue('ТОП-ЛИГА');
  await expect(dialog(page)).toContainText('Проверьте допуск команды');
  await expect(field(page, 'Стоимость, ₽')).toHaveValue('800');
  await field(page, 'Дата игры').fill('27.12.2026');
  await select.selectOption({ label: 'Квиз, плиз! · Кино и музыка · Семейная 6+' });
  await expect(field(page, 'Лига')).toHaveValue('');
  await expect(dialog(page)).not.toContainText('Проверьте допуск команды');
  await expect(field(page, 'Время начала')).toHaveValue('15:30');
  await expect(field(page, 'Стоимость, ₽')).toHaveValue('700');
  await fits(page);
  await select.selectOption({ label: 'Квиз, плиз! · Кино и музыка · 90–00-е' });
  await expect(field(page, 'Цена')).toHaveValue('UNKNOWN');
  await expect(field(page, 'Стоимость, ₽')).toHaveCount(0);
  await select.selectOption({ label: 'Квиз, плиз! · Караоке' });
  await expect(field(page, 'Дата игры')).toHaveValue('27.12.2026');
  await expect(field(page, 'Площадка')).toHaveValue('Авеню 12');
  await expect(field(page, 'Адрес')).toHaveValue('ул. Решетникова, 12, Московский рынок, 2 этаж');
  await expect(field(page, 'Стоимость, ₽')).toHaveValue('700');
  await field(page, 'Название').fill('Караоке · Хиты нулевых');
  await field(page, 'Номер').fill('8');
  await field(page, 'Стоимость, ₽').fill('750');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes).toHaveLength(1);
  expect(writes[0].body).toMatchObject({ fields: {
    organizer: 'Квиз, плиз!', series: 'Караоке', league: null, number: '8', title: 'Караоке · Хиты нулевых',
    startsAt: '2026-12-27T16:00:00.000Z', bookingDeadlineAt: '2026-12-27T15:00:00.000Z',
    price: { unit: 'PER_PERSON', amountKopecks: 75000 }, venue: 'Авеню 12', organizerUrl: null,
  } });
});

test('избранное команды заменяет стартовый пример и переносит условия на новую дату', async ({ page }) => {
  const { writes } = await setup(page);
  await page.route('**/templates?includeHistory=true', route => route.fulfill({ json: {
    items: [], history: [{
      title: 'Вечерний блиц', organizer: 'Jack Quiz', series: 'Блиц', league: '', season: 'Зима',
      startTime: '20:15', durationMinutes: 150, venue: { name: 'Сцена', address: 'Невский, 10' },
      price: { unit: 'PER_TEAM', amountKopecks: 280000, sourceText: null, extra: null },
      captainId: me.userId, organizerLimit: 9,
      defaults: { ...defaults, minToBook: 3, capacity: 7, waitlistEnabled: false, deadlineMinutesBeforeStart: 120 },
    }],
  } }));
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  const select = field(page, 'Шаблон');
  await expect(select.locator('optgroup[label="Избранное команды"] option')).toHaveCount(1);
  await expect(select.locator('option').filter({ hasText: 'Jack Quiz · Блиц' })).toHaveCount(1);
  await select.selectOption({ label: 'Jack Quiz · Блиц' });
  await expect(field(page, 'Название')).toHaveValue('Вечерний блиц');
  await expect(field(page, 'Капитан')).toHaveValue(me.userId);
  await expect(field(page, 'Лимит мест')).toHaveValue('7');
  await expect(field(page, 'Минимум для брони')).toHaveValue('3');
  await expect(field(page, 'Вести резерв')).not.toBeChecked();
  await expect(field(page, 'Стоимость, ₽')).toHaveValue('2800');
  await expect(field(page, 'Площадка')).toHaveValue('Сцена');
  await expect(field(page, 'Ссылка на игру или бронь')).toHaveValue('');
  await expect(field(page, 'Номер')).toHaveValue('');
  await button(page, 'Сохранить черновик').tap();
  await expect(field(page, 'Дата игры')).toHaveAttribute('aria-invalid', 'true');
  await field(page, 'Дата игры').fill('28.12.2026');
  await expect(field(page, 'Окончание')).toHaveValue('28.12.2026 22:45');
  await field(page, 'Время начала').fill('22:00');
  await expect(field(page, 'Окончание')).toHaveValue('29.12.2026 00:30');
  await expect(field(page, 'Срок подачи заявки')).toHaveValue('28.12.2026 20:00');
  await field(page, 'Стоимость, ₽').fill('3200');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes).toHaveLength(1);
  expect(writes[0].body).toMatchObject({ joinCreator: false, fields: {
    series: 'Блиц', price: { unit: 'PER_TEAM', amountKopecks: 320000 }, organizerLimit: 9,
    number: null, organizerUrl: null, startsAt: '2026-12-28T19:00:00.000Z',
  } });
});

test('ручная игра, шаблон, локальное время, адрес, лимит и участие автора', async ({ page }) => {
  const { writes, ranges } = await setup(page);
  await open(page);
  expect(ranges[0].get('from')).toBe('2026-12-21T21:00:00.000Z');
  expect(ranges[0].get('to')).toBe('2027-01-04T21:00:00.000Z');
  await week(page, 2).tap();
  await expect(week(page, 2)).toHaveAttribute('aria-pressed', 'true');
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  await fits(page);
  await expect(field(page, 'Капитан')).toHaveValue(team.memberId);
  await expect(field(page, 'Лимит мест')).toHaveValue('8');
  await expect(field(page, 'Я тоже играю')).not.toBeChecked();
  await field(page, 'Шаблон').selectOption('films');
  const icons = dialog(page).getByRole('group', { name: 'Иконка игры' });
  await expect(icons.getByRole('button')).toHaveCount(6);
  await expect(icons.getByRole('button', { pressed: true })).toHaveCount(1);
  await button(page, 'Хлопушка').tap();
  await expect(field(page, 'Капитан')).toHaveValue(me.userId);
  await expect(field(page, 'Лимит мест')).toHaveValue('6');
  await expect(field(page, 'Вести резерв')).not.toBeChecked();
  await field(page, 'Название').fill(manual.fields.title);
  await field(page, 'Начало').fill('21.12.2026 20:00');
  await field(page, 'Окончание').fill('21.12.2026 19:00');
  await field(page, 'Лимит организатора').fill('5');
  await field(page, 'Ссылка на игру или бронь').fill('http://example.org/');
  await button(page, 'Сохранить черновик').tap();
  for (const label of ['Начало', 'Окончание', 'Адрес', 'Площадка', 'Лимит мест', 'Ссылка на игру или бронь']) {
    await expect(field(page, label)).toHaveAttribute('aria-invalid', 'true');
  }
  expect(writes).toEqual([]);
  await expect(button(page, 'Хлопушка')).toHaveAttribute('aria-pressed', 'true');
  await field(page, 'Начало').fill('24.12.2026 20:00');
  await field(page, 'Окончание').fill('');
  await field(page, 'Адрес').fill(manual.fields.address);
  await field(page, 'Площадка').fill(manual.fields.venue);
  await field(page, 'Лимит мест').fill('5');
  await field(page, 'Я тоже играю').check();
  await field(page, 'Ссылка на игру или бронь').fill('https://example.org/register');
  await expect(dialog(page).getByRole('link')).toHaveText('example.org');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(writes).toHaveLength(1);
  expect(writes[0].body).toMatchObject({
    ...manual, templateKey: 'films', fields: {
      ...manual.fields, startsAt: '2026-12-24T17:00:00.000Z', bookingDeadlineAt: '2026-12-24T16:00:00.000Z',
      capacity: 5, minToBook: 4, captainId: me.userId, waitlistEnabled: false, icon: 'film',
    },
  });
  expect(writes[0].body).not.toHaveProperty('fields.bookingStatus');
});

test('ручной черновик сохраняет бронь, число мест и лимит независимо', async ({ page }) => {
  const { preview, draft } = await setup(page);
  preview.games.length = 0;
  const game = structuredClone(draft);
  const management = { ...detail.management, catalogEventId: null };
  const changes: unknown[] = [];
  await page.route(url => url.pathname === root + '/games' || url.pathname === root + '/games/' + game.gameId, async route => {
    const request = route.request();
    if (request.method() !== 'GET') {
      const body = request.postDataJSON();
      changes.push(body.fields);
      if (request.method() === 'POST') {
        Object.assign(game.conditions, body.fields);
        preview.games.push(game);
      } else {
        expect(body.expectedVersion).toBe(game.version);
        game.version++;
      }
      const { bookingStatus, confirmedSeats, capacity, note } = body.fields;
      if (bookingStatus !== undefined) game.bookingStatus = bookingStatus;
      if (confirmedSeats !== undefined) game.confirmedSeats = confirmedSeats;
      if (capacity !== undefined) management.capacity = capacity;
      if (note !== undefined) game.note = note;
      management.prebooked = game.bookingStatus === 'CONFIRMED';
      game.roster.capacity = Math.min(management.capacity, game.confirmedSeats ?? management.capacity);
      game.roster.availableSeats = game.roster.capacity;
    }
    return route.fulfill({ json: { ...detail, game, management } });
  });
  const booking = field(page, 'Бронь подтверждена');
  const seats = field(page, 'Подтверждено мест');
  const edit = async () => {
    const card = dialog(page).getByRole('article').filter({ hasText: prebooked.fields.title });
    await card.locator('.schedule-toggle').tap();
    await card.getByRole('button', { name: 'Изменить' }).tap();
  };

  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  await expect(booking).not.toBeChecked();
  await expect(seats).toHaveCount(0);
  const selectedIcon = dialog(page).getByRole('group', { name: 'Иконка игры' }).getByRole('button', { pressed: true });
  const suggested = await selectedIcon.innerText();
  await field(page, 'Название').fill(prebooked.fields.title);
  await field(page, 'Начало').fill('24.12.2026 20:00');
  await field(page, 'Площадка').fill(prebooked.fields.venue);
  await field(page, 'Адрес').fill(prebooked.fields.address);
  await booking.check();
  await seats.fill('6');
  await button(page, 'Сохранить черновик').tap();
  await expect(dialog(page)).toContainText('Черновик сохранён');
  expect(changes[0]).toMatchObject({ ...prebooked.fields, startsAt: '2026-12-24T17:00:00.000Z' });

  await edit();
  await expect(selectedIcon).toHaveText(suggested);
  await expect(booking).toBeChecked();
  await expect(seats).toHaveValue('6');
  await expect(field(page, 'Минимум для брони')).toHaveValue('4');
  await expect(field(page, 'Лимит мест')).toHaveValue('8');
  await field(page, 'Заметка').fill('Уточнили время сбора');
  await button(page, 'Сохранить черновик').tap();
  await button(page, 'Предпросмотр · 1').tap();
  await expect(dialog(page)).toContainText('Бронь подтверждена · мест 6');
  await expect(dialog(page)).toContainText('Доступно мест · 6');
  expect(changes[1]).toEqual({ note: 'Уточнили время сбора' });

  await button(page, '‹ Расписание').tap();
  await edit();
  await expect(seats).toHaveValue('6');
  await seats.fill('');
  await button(page, 'Сохранить черновик').tap();
  await button(page, 'Предпросмотр · 1').tap();
  await expect(dialog(page)).toContainText('Бронь подтверждена · без фиксированного числа мест');
  await expect(dialog(page)).toContainText('Доступно мест · 8');
  expect(changes[2]).toEqual({ confirmedSeats: null });

  await button(page, '‹ Расписание').tap();
  await edit();
  await expect(booking).toBeChecked();
  await expect(seats).toHaveValue('');
  await booking.uncheck();
  await button(page, 'Сохранить черновик').tap();
  await button(page, 'Предпросмотр · 1').tap();
  await expect(dialog(page)).toContainText('Заявка не подана');
  await expect(dialog(page)).toContainText('Доступно мест · 8');
  expect(changes[3]).toEqual({ bookingStatus: 'NOT_REQUESTED' });
});

for (const stage of ['preview', 'publish']) {
  const before = stage === 'preview' ? 'предпросмотра' : 'подтверждения';
  test(`автор вышел до ${before} — снять автозапись и заново подтвердить игру`, async ({ page }) => {
    const { preview, draft, writes } = await setup(page);
    const changes: unknown[] = [];
    await page.route('**/schedule/' + stage, route => route.fulfill({ status: 409, json: inactive }), { times: 1 });
    await page.route('**/games/' + draft.gameId, route => {
      if (route.request().method() === 'PATCH') {
        changes.push(route.request().postDataJSON());
        draft.version++;
        preview.previewVersion = 'corrected';
      }
      const management = { ...detail.management, inactiveCreator: !changes.length || undefined };
      const game = stage === 'publish' && !changes.length ? { ...draft, captain: null } : draft;
      return route.fulfill({ json: { ...detail, game, management } });
    });
    await open(page);
    await selectDraft(page);
    await button(page, 'Предпросмотр · 1').tap();
    if (stage === 'publish') await button(page, /Опубликовать/).tap();
    await expect(dialog(page).getByRole('alert')).toContainText('Автор игры «60 секунд»');
    await expect(button(page, /Опубликовать/)).toHaveCount(0);
    await button(page, 'Исправить черновик').tap();
    const clear = field(page, 'Снять автозапись автора');
    await expect(clear).not.toBeChecked();
    await expect(field(page, 'Я тоже играю')).toHaveCount(0);
    await expect(dialog(page)).toContainText('никто не займёт место автора');
    await fits(page);
    await button(page, 'Сохранить черновик').tap();
    if (stage === 'publish') {
      await expect(dialog(page)).toContainText('Выберите действующего участника');
      await field(page, 'Капитан').selectOption(draft.captain.memberId);
    } else {
      await expect(dialog(page)).toContainText('Измените хотя бы одно поле');
    }
    await clear.check();
    await button(page, 'Сохранить черновик').tap();
    await expect(dialog(page)).toContainText('Автозапись снята');
    expect(changes).toEqual([stage === 'publish'
      ? { ...correction, fields: { captainId: draft.captain.memberId } } : correction]);
    await expect(button(page, /Опубликовать/)).toHaveCount(0);
    await button(page, 'Предпросмотр · 1').tap();
    await button(page, /Опубликовать/).tap();
    await expect(dialog(page)).toContainText('Запись открыта');
    const drafts = [{ gameId: draft.gameId, expectedVersion: 2 }];
    expect(writes.slice(-2).map(w => w.body)).toEqual([{ drafts }, { drafts, expectedPreviewVersion: 'corrected' }]);
  });
}

test('новая подборка включает только выбранные черновики нужной версии', async ({ page }) => {
  const { existing, draft } = await setup(page);
  await open(page);
  await selectDraft(page);
  for (const games of [[existing, draft], [{ ...draft, version: draft.version + 1 }]]) {
    await page.route('**/schedule/preview', route => route.fulfill({ json: { ...selectedPreview, games } }), { times: 1 });
    await button(page, /Предпросмотр/).tap();
    await expect(dialog(page).getByRole('alert')).toContainText('Условия изменились');
    await expect(button(page, /Опубликовать/)).toHaveCount(0);
  }
  await page.route('**/schedule/preview', route => route.fulfill({ json: selectedPreview }), { times: 1 });
  await button(page, /Предпросмотр/).tap();
  await expect(button(page, /Опубликовать/)).toBeEnabled();
  await expect(dialog(page).getByRole('article')).toHaveCount(1);
});

test('после трёх игр публикуется только четвёртая, двойное нажатие и повтор только её доставки', async ({ page }) => {
  const { writes, delivery, existing, schedule, earlier } = await setup(page);
  for (const [index, title] of ['Кино', 'Музыка'].entries()) {
    const game = structuredClone(existing);
    game.gameId = earlier.gameIds[index + 1];
    game.conditions.title = title;
    schedule.push(game);
  }
  await open(page);
  await fits(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  await expect(dialog(page)).toContainText(selectedPreview.pinText);
  await expect(dialog(page).getByRole('article')).toHaveCount(1);
  await expect(dialog(page)).not.toContainText('60 секунд №5');
  await expect(dialog(page)).not.toContainText('Кино');
  await expect(dialog(page)).not.toContainText('Музыка');
  await expect(dialog(page)).toContainText(`Текст · ${selectedPreview.pinSize.used} из 4096`);
  await expect(dialog(page)).toContainText('Компактный');
  await fits(page);
  await button(page, 'Опубликовать 1 игру в «Север»').evaluate((el: HTMLButtonElement) => { el.click(); el.click(); });
  await expect(dialog(page)).toContainText('Запись открыта');
  await expect(button(page, /Публикации|Проверить доставку/)).toHaveCount(0);
  expect(writes.map(w => w.body)).toEqual([{ drafts: publish.drafts }, publish]);
  delivery.status = 'FAILED';
  await button(page, 'Обновить расписание').tap();
  await button(page, /Не удалось отправить сообщение/).tap();
  await expect(dialog(page).getByLabel('Подборка')).toHaveValue(published.publicationId);
  await button(page, 'Повторить доставку').tap();
  await expect(dialog(page)).toContainText('Обновляем сообщение');
  expect(writes.map(w => w.path)).toEqual(['/schedule/preview', '/schedule/publish', '/publications/' + published.publicationId + '/repair']);
  await button(page, '‹ Расписание').tap();
  await week(page, 0).tap();
  await expect(dialog(page)).toContainText('60 секунд №5');
});

test('предпросмотр показывает обложку, состав и кнопки без возможности записи', async ({ page }) => {
  const { preview, draft, writes } = await setup(page);
  draft.conditions.organizer = '60 секунд';
  draft.conditions.title = 'Первая лига';
  const lines: { bold?: string; text?: string }[] = [
    { bold: '60 секунд · Первая лига №6' },
    { bold: '📅 Вт, 29 декабря · 19:30' },
    { text: '📍 ЕдаВеда · Петроградская наб., 20\n🎟️ 700 ₽ с человека\n👤 Капитан Дима' },
    { text: '✅ Бронь подтверждена' },
    { bold: 'Состав ', text: '4/6 · Дима, Юля, Петя, Ева' },
    { text: 'Свободных мест · 2' },
  ];
  preview.pinText = lines.map(l => (l.bold ?? '') + (l.text ?? '')).join('\n');
  preview.pinSize = { format: 'rich', used: Array.from(preview.pinText).length, limit: 32768 };
  Object.assign(preview, { compact: false, pinCards: [{ cover: 'club60', lines, buttons: ['Записаться', 'Выписаться'] }] });
  await open(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  const post = dialog(page).getByRole('group', { name: 'Предпросмотр сообщения в Telegram' });
  await expect(post.getByRole('img', { name: '60 секунд' })).toBeVisible();
  await expect(post.locator('strong').first()).toHaveText('60 секунд · Первая лига №6');
  await expect(post).toContainText('Состав 4/6 · Дима, Юля, Петя, Ева');
  await expect(post.getByRole('button')).toHaveCount(0);
  await post.getByText('Записаться', { exact: true }).tap();
  expect(writes.map(w => w.path)).toEqual(['/schedule/preview']);
  await fits(page);
  await page.emulateMedia({ colorScheme: 'dark' });
  await expect(post.getByText('Выписаться', { exact: true })).toBeVisible();
  await fits(page);
});

test('длинный rich, переполнение на сервере и защита действующей публикации', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'dark' });
  const { existing, draft, preview, writes } = await setup(page);
  draft.conditions.startsAt = existing.conditions.startsAt;
  preview.warnings.push('Проверьте условия афиши');
  preview.pinText = 'Д'.repeat(4300);
  preview.pinSize = { format: 'rich', used: 4300, limit: 32768 };
  await open(page);
  await expect(dialog(page).getByText('Пересечение по времени')).toHaveCount(2);
  await dialog(page).getByRole('checkbox').check();
  await button(page, /Предпросмотр/).tap();
  await expect(button(page, /Опубликовать/)).toBeEnabled();
  await expect(dialog(page)).toContainText('Rich · 4300 из 32768');
  await expect(dialog(page)).toContainText('Проверьте условия афиши');
  await expect(dialog(page)).toContainText('Пересечение по времени');
  await fits(page);
  await button(page, /Расписание/).tap();
  await page.route('**/schedule/preview', r => r.fulfill({ status: 409, json: { ...conflict, code: 'PIN_TOO_LARGE' } }), { times: 1 });
  await button(page, /Предпросмотр/).tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Выберите меньше игр');
  await expect(dialog(page).getByRole('checkbox')).toBeChecked();
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  expect(writes.every(w => w.path === '/schedule/preview')).toBe(true);
});

for (const explicit of [true, false]) {
  test('завершённая сегодня игра не блокирует предпросмотр, явное окончание ' + explicit, async ({ page }) => {
    const { existing, draft, preview } = await setup(page);
    existing.conditions.startsAt = explicit ? '2026-12-22T05:00:00Z' : '2026-12-22T03:00:00Z';
    const game = explicit ? { ...existing, conditions: { ...existing.conditions, endsAt: '2026-12-22T06:00:00Z' } } : existing;
    await page.route('**/manage/games*', r => r.fulfill({ json: { items: [game, draft] } }));
    await page.route('**/schedule/preview', r => r.fulfill({ json: { ...preview, games: [draft] } }));
    await open(page);
    await selectDraft(page);
    await button(page, /Предпросмотр/).tap();
    await expect(button(page, /Опубликовать/)).toBeEnabled();
  });
}

test('игра у границы окна остаётся на своей календарной дате после смены зоны команды', async ({ page }) => {
  const { existing } = await setup(page);
  existing.timeZone = 'Europe/Kaliningrad';
  existing.conditions.startsAt = '2026-12-21T21:30:00Z';
  await open(page);
  const day = dialog(page).getByRole('article').filter({ has: page.locator('time[datetime="2026-12-21"]') });
  await expect(day).toContainText('23:30 · Europe/Kaliningrad');
  await day.locator('.schedule-toggle').tap();
  await day.getByRole('button', { name: 'Отменить игру' }).tap();
  await expect(dialog(page)).toContainText('23:30 · Europe/Kaliningrad');
});

test('14 длинных названий, вместимость с бронью и сокращение выбора до отправки', async ({ page }) => {
  const { draft, preview, writes } = await setup(page);
  for (let i = 0; i < 14; i++) {
    const game = i ? structuredClone(draft) : draft;
    game.gameId = crypto.randomUUID();
    game.conditions.title = 'Игра ' + (i + 1) + ' · ' + '🎲 Квиз & друзья '.repeat(8);
    if (i) preview.games.push(game);
  }
  preview.pinText = preview.games.map(g => g.conditions.title).join('\n');
  preview.pinSize.used = preview.pinText.length;
  await open(page);
  await week(page, 1).tap();
  const choices = dialog(page).getByRole('checkbox');
  await expect(choices).toHaveCount(14);
  for (const choice of await choices.all()) await choice.check();
  await button(page, 'Предпросмотр · 14').tap();
  await expect(dialog(page).getByRole('article')).toHaveCount(14);
  await expect(dialog(page)).toContainText(preview.pinText);
  await expect(dialog(page)).toContainText('Бронь подтверждена · мест 6');
  await expect(dialog(page)).toContainText('Состав 0/6');
  await fits(page);
  await button(page, /Расписание/).tap();
  preview.pinText = preview.games.map(g => g.conditions.title + ' · ' + 'Игрок '.repeat(40)).join('\n');
  preview.pinSize.used = preview.pinText.length;
  expect(preview.pinSize.used).toBeGreaterThan(preview.pinSize.limit);
  await button(page, 'Предпросмотр · 14').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Выберите меньше игр');
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  await page.route('**/schedule/preview', route => route.fulfill({
    status: 409, json: { ...conflict, code: 'PIN_TOO_LARGE' },
  }), { times: 1 });
  await button(page, 'Предпросмотр · 14').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Даже компактное сообщение не помещается');
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  await expect(dialog(page).locator('input:checked')).toHaveCount(14);
  await choices.last().uncheck();
  await expect(button(page, 'Предпросмотр · 13')).toBeEnabled();
  expect(writes.map(w => w.path)).toEqual(['/schedule/preview', '/schedule/preview']);
});

test('прежний ответ публикации без идентификатора требует сверки списка', async ({ page }) => {
  const { draft, delivery } = await setup(page);
  await open(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  await page.route('**/schedule/publish', route => {
    delivery.status = 'FAILED';
    draft.status = 'PUBLISHED';
    return route.fulfill({ json: legacyPublished });
  });
  await button(page, /Опубликовать/).tap();
  await button(page, /Не удалось отправить сообщение/).tap();
  await expect(dialog(page).getByLabel('Подборка')).toHaveValue(published.publicationId);
  await expect(dialog(page).getByRole('option')).toHaveCount(2);
});

test('переполнение повторно проверяется при публикации', async ({ page }) => {
  const { existing, draft, preview } = await setup(page);
  existing.conditions.startsAt = '2026-12-22T03:00:10Z';
  await page.route('**/schedule/preview', r => r.fulfill({ json: {
    ...preview, games: [draft], asOf: '2026-12-22T06:00:10Z',
  } }));
  await page.route('**/schedule/publish', r => r.fulfill({ status: 409, json: { ...conflict, code: 'PIN_TOO_LARGE' } }));
  await open(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  await button(page, /Опубликовать/).tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Выберите меньше игр');
  await expect(dialog(page).getByRole('checkbox')).toBeChecked();
});

for (const [code, message] of [
  ['CAPACITY_BELOW_ROSTER', 'меньше текущего состава'],
  ['WAITLIST_NOT_EMPTY', 'резерв'],
]) {
  test('конфликт состава сохраняет правку и показывает причину ' + code, async ({ page }) => {
    const { existing } = await setup(page);
    await open(page);
    await more(page);
    await button(page, /^Изменить$/).tap();
    await field(page, 'Лимит').fill('7');
    await button(page, 'Проверить изменения').tap();
    await page.route('**/games/' + existing.gameId, r => r.fulfill({ status: 409, json: { ...conflict, code } }));
    await button(page, 'Подтвердить изменения').tap();
    await expect(dialog(page).getByRole('alert')).toContainText(message);
    await expect(field(page, 'Лимит')).toHaveValue('7');
  });
}

test('переполнение сообщения при правке возвращает к полям и позволяет сократить адрес', async ({ page }) => {
  const { existing, writes } = await setup(page);
  await open(page);
  await more(page);
  await button(page, /^Изменить$/).tap();
  await field(page, 'Название').fill('Новая игра');
  await field(page, 'Адрес').fill('Невский проспект, 10');
  await button(page, 'Проверить изменения').tap();
  await page.route('**/games/' + existing.gameId, route => route.fulfill({
    status: 409, json: { ...conflict, code: 'PIN_TOO_LARGE' },
  }), { times: 1 });
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Сократите');
  await expect(field(page, 'Название')).toHaveValue('Новая игра');
  await expect(field(page, 'Адрес')).toHaveValue('Невский проспект, 10');
  await field(page, 'Адрес').fill('Невский, 10');
  await button(page, 'Проверить изменения').tap();
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page)).toContainText('Изменения сохранены');
  expect(writes.at(-1)?.body).toMatchObject({ fields: { title: 'Новая игра', address: 'Невский, 10' } });
});

test('конфликт двух редакторов требует нового предпросмотра с актуальной версией', async ({ page }) => {
  const { preview, draft, writes } = await setup(page);
  await open(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  await page.route('**/schedule/publish', r => {
    draft.version++;
    draft.conditions.title = 'Правка другого капитана';
    preview.previewVersion = 'week-north-8';
    return r.fulfill({ status: 409, json: conflict });
  }, { times: 1 });
  await button(page, /Опубликовать/).tap();
  await expect(dialog(page)).toContainText('Правка другого капитана');
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  await button(page, /Предпросмотр/).tap();
  await button(page, /Опубликовать/).tap();
  await expect(dialog(page)).toContainText('Запись открыта');
  expect(writes.at(-1)?.body).toEqual({
    drafts: [{ gameId: draft.gameId, expectedVersion: 2 }], expectedPreviewVersion: 'week-north-8',
  });
});

async function expectArchivedCancellation(page: Page, title: string, reason: string | null) {
  await button(page, '‹ Все игры').tap();
  await page.getByRole('button', { name: 'Архив', exact: true }).tap();
  const card = page.getByRole('article', { name: title, exact: true });
  await card.getByRole('button', { name: title, exact: true }).tap();
  await expect(card).toContainText('Игра отменена');
  await expect(card.getByRole('region', { name: 'Запись на момент отмены' })).toBeVisible();
  if (reason === null) {
    await expect(card.locator('.archive-cancellation')).toHaveCount(0);
  } else {
    await expect(card.getByText(reason, { exact: true })).toBeVisible();
  }
}

test('перенос с уведомлением, отмена только выбранной игры в тот же день', async ({ page }) => {
  const { existing, draft, writes } = await setup(page);
  draft.conditions.startsAt = existing.conditions.startsAt;
  await open(page);
  await more(page);
  await button(page, /^Изменить$/).tap();
  await expect(field(page, 'Лимит')).toHaveValue('8');
  await field(page, 'Начало').fill('22.12.2026 20:30');
  await button(page, 'Проверить изменения').tap();
  await expect(dialog(page)).toContainText('Предпросмотр уведомления');
  await expect(dialog(page)).toContainText('19:30');
  await expect(dialog(page)).toContainText('20:30');
  expect(writes).toHaveLength(0);
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page)).toContainText('Изменения сохранены');
  expect(writes[0]).toMatchObject({ method: 'PATCH', path: '/games/' + existing.gameId });
  expect(writes[0].body).toEqual({ expectedVersion: 4, confirmedStartsAt: '2026-12-22T16:30:00Z', fields: { startsAt: '2026-12-22T17:30:00.000Z' } });
  await more(page);
  await button(page, 'Отменить игру').tap();
  await expect(dialog(page)).toContainText('Отменить «60 секунд» в «Север»?');
  const reason = '  Площадка закрыта  ';
  await field(page, 'Причина отмены (необязательно)').fill(reason);
  expect(writes).toHaveLength(1);
  await button(page, 'Подтвердить отмену').tap();
  await expect(dialog(page)).toContainText('Игра отменена');
  await expect(dialog(page)).toContainText('60 секунд №6');
  expect(writes.slice(1)).toEqual([{
    method: 'POST', path: '/games/' + existing.gameId + '/cancel', key: expect.any(String),
    body: { expectedVersion: 4, reason },
  }]);
  await expectArchivedCancellation(page, existing.conditions.title, reason);
});

for (const [label, reason] of [['пустое поле', ''], ['только пробелы', '   ']]) {
  test('отмена без причины · ' + label, async ({ page }) => {
    const { existing, writes } = await setup(page);
    await open(page);
    await more(page);
    await button(page, 'Отменить игру').tap();
    await expect(dialog(page)).toContainText('Отменить «60 секунд» в «Север»?');
    await field(page, 'Причина отмены (необязательно)').fill(reason);
    expect(writes).toHaveLength(0);
    await expect(button(page, 'Подтвердить отмену')).toBeEnabled();
    await button(page, 'Подтвердить отмену').tap();
    await expect(dialog(page)).toContainText('Игра отменена');
    expect(writes).toEqual([{
      method: 'POST', path: '/games/' + existing.gameId + '/cancel', key: expect.any(String),
      body: { expectedVersion: 4, reason: null },
    }]);
    await expectArchivedCancellation(page, existing.conditions.title, null);
  });
}

test('лимит меняется только после подтверждения выбранной даты', async ({ page }) => {
  const { existing, writes } = await setup(page);
  await open(page);
  await more(page);
  await button(page, /^Изменить$/).tap();
  await field(page, 'Лимит').fill('7');
  await button(page, 'Проверить изменения').tap();
  await expect(dialog(page)).toContainText('22 дек');
  await expect(dialog(page)).toContainText('Лимит · 8');
  await expect(dialog(page)).toContainText('Лимит · 7');
  await button(page, 'Вернуться к правке').tap();
  expect(writes).toHaveLength(0);
  await button(page, 'Проверить изменения').tap();
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page)).toContainText('Изменения сохранены');
  expect(writes).toHaveLength(1);
  expect(writes[0].path).toBe('/games/' + existing.gameId);
  expect(writes[0].body).toEqual({ expectedVersion: 4, confirmedStartsAt: existing.conditions.startsAt, fields: { capacity: 7 } });
});

test('после потери прав редактор закрывается, в чужой команде входа нет', async ({ page }) => {
  await setup(page);
  await open(page);
  await button(page, '＋ Игра').tap();
  await button(page, /Создать вручную/).tap();
  await expect(field(page, 'Название')).toBeVisible();
  await page.route('**/api/v1/me', route => route.fulfill({ json: { ...me, teams: [me.teams[1]] } }));
  await page.evaluate(() => {
    window.dispatchEvent(new Event('blur'));
    window.dispatchEvent(new Event('focus'));
  });
  await expect(dialog(page)).toHaveCount(0);
  await page.getByRole('combobox', { name: 'Команда' }).selectOption(me.teams[1].teamId);
  await expect(page.getByRole('button', { name: 'Управление' })).toHaveCount(0);
});

test('ошибка поля от API и повтор с тем же ключом после обрыва связи', async ({ page }) => {
  const { existing, writes } = await setup(page);
  const target = '**' + root + '/games/' + existing.gameId;
  await open(page);
  await more(page);
  await button(page, /^Изменить$/).tap();
  await field(page, 'Адрес').fill('Новый адрес');
  await button(page, 'Проверить изменения').tap();
  await page.route(target, route => route.fulfill({ status: 422, json: {
    ...conflict, code: 'VALIDATION_ERROR', message: 'Проверьте адрес',
    fieldErrors: [{ field: 'fields.address', message: 'Укажите номер дома' }],
  } }), { times: 1 });
  await button(page, 'Подтвердить изменения').tap();
  await expect(field(page, 'Адрес')).toHaveAccessibleDescription('Укажите номер дома');
  await field(page, 'Адрес').fill('Новый адрес, 10');
  await button(page, 'Проверить изменения').tap();
  let firstKey = '';
  await page.route(target, route => {
    firstKey = route.request().headers()['idempotency-key'];
    return route.abort('timedout');
  }, { times: 1 });
  await button(page, 'Подтвердить изменения').tap();
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('Изменения сохранены');
  expect(firstKey).toBeTruthy();
  expect(writes[0].key).toBe(firstKey);
});

test('внутренняя ошибка сохраняет введённые условия и ключ повтора', async ({ page }) => {
  const { existing, writes } = await setup(page);
  await open(page);
  await more(page);
  await button(page, /^Изменить$/).tap();
  await field(page, 'Адрес').fill('Новый адрес, 10');
  await button(page, 'Проверить изменения').tap();
  let key = '';
  await page.route('**/games/' + existing.gameId, r => {
    key = r.request().headers()['idempotency-key'];
    return r.fulfill({ status: 500, json: { ...conflict, code: 'INTERNAL_ERROR' } });
  }, { times: 1 });
  await button(page, 'Подтвердить изменения').tap();
  await expect(dialog(page).getByRole('alert')).toContainText(conflict.requestId);
  await expect(dialog(page)).toContainText('Новый адрес, 10');
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('Изменения сохранены');
  expect(writes[0].key).toBe(key);
});

test('при потере ответа публикация сверяется с сервером', async ({ page }) => {
  const { draft, writes, delivery } = await setup(page);
  await open(page);
  await selectDraft(page);
  await button(page, /Предпросмотр/).tap();
  await page.route('**/schedule/publish', route => {
    draft.status = 'PUBLISHED';
    Object.assign(delivery, { status: 'UNKNOWN', review: { jobId: crypto.randomUUID(), attempt: 1 } });
    return route.abort('timedout');
  }, { times: 1 });
  await button(page, /Опубликовать/).tap();
  await button(page, 'Повторить запрос').tap();
  await expect(dialog(page)).toContainText('Игры уже опубликованы');
  await button(page, /Проверьте, есть ли сообщение в чате/).tap();
  await expect(button(page, /Проверил, сообщения нет/)).toBeVisible();
  expect(writes.map(w => w.path)).toEqual(['/schedule/preview']);
});

test('выбор из двух недель и новый предпросмотр после смены набора', async ({ page }) => {
  const { preview, draft, writes } = await setup(page);
  const extra = structuredClone(draft);
  extra.gameId = '00000000-0000-4000-8000-000000000018';
  extra.conditions.startsAt = '2026-12-24T17:00:00Z';
  extra.conditions.title = 'Кино';
  preview.games.push(extra);
  preview.pinText += '\n24.12 20:00 Кино';
  await open(page);
  await dialog(page).getByRole('checkbox').check();
  await selectDraft(page);
  await button(page, 'Предпросмотр · 2').tap();
  await expect(button(page, 'Опубликовать 2 игры в «Север»')).toBeEnabled();
  expect(writes[0].body).toEqual({ drafts: [...publish.drafts, { gameId: extra.gameId, expectedVersion: 1 }] });
  await button(page, /Расписание/).tap();
  await week(page, 0).tap();
  await dialog(page).getByRole('checkbox').uncheck();
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  preview.games.pop();
  preview.pinText = selectedPreview.pinText;
  await button(page, 'Предпросмотр · 1').tap();
  await expect(button(page, 'Опубликовать 1 игру в «Север»')).toBeEnabled();
  expect(writes[1].body).toEqual({ drafts: publish.drafts });
});

test('ответ старого предпросмотра с опубликованными играми нельзя отправить', async ({ page }) => {
  await setup(page);
  await open(page);
  await selectDraft(page);
  await page.route('**/schedule/preview', route => route.fulfill({ json: example }), { times: 1 });
  await button(page, /Предпросмотр/).tap();
  await expect(dialog(page).getByRole('alert')).toContainText('Предпросмотр устарел');
  await expect(button(page, /Опубликовать/)).toHaveCount(0);
  await expect(dialog(page).getByRole('checkbox')).toBeChecked();
});
