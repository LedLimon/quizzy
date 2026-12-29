import { expect, test } from 'vitest';
import me from '../../../contracts/examples/me.json';
import { initialForm, readForm } from './form';
import type { EditorData } from './form';
import { schedulePeriod, toInstant } from './time';
import { editionTitle, seriesChoices } from './series';

const data: EditorData = {
  team: { ...me.teams[0], role: 'CAPTAIN' },
  members: [{ memberId: me.teams[0].memberId, displayName: me.teams[0].displayName }], templates: [],
  defaults: {
    minToBook: 4, capacity: 8, deadlineMinutesBeforeStart: null, waitlistEnabled: true,
    reminders: { localTime: '12:00', dayBefore: false, twoHoursBefore: false },
  },
};
const online = {
  ...initialForm(data), title: 'Кино', startsAt: '2099-12-29T20:00', season: 'Зима 2100',
  format: 'ONLINE' as const, instructions: 'Смотрите ссылку в чате', address: 'Не показывать',
};

test('заготовки Петербурга не попадают в другие города, а избранное не зависит от регистра', () => {
  const defaults = { ...data.defaults, showPrice: false, showAddress: false };
  expect(seriesChoices('Москва', defaults).choices).toHaveLength(0);
  const starters = seriesChoices('Санкт-Петербург', defaults);
  const classic = starters.choices.find(c => c.label === 'Квиз, плиз! · Классика')!.game;
  const game = { ...classic, series: 'КЛАССИКА', captainId: 'бывший-участник', startTime: '15:00' };
  const { choices } = seriesChoices('СПб', defaults, [game]);
  expect(choices).toHaveLength(starters.choices.length);
  expect(choices[0]).toMatchObject({ fromHistory: true, game });
  const form = initialForm(data, undefined, choices[0].game);
  expect(form).toMatchObject({
    clock: '15:00', day: '', captainId: data.team.memberId, joinCreator: false, showPrice: false, showAddress: false,
  });
});

test('заголовок показывает номер выпуска один раз', () => {
  expect(editionTitle('Игра', '#12.1')).toBe('Игра №12.1');
  expect(editionTitle('Блиц №14', '14')).toBe('Блиц №14');
  expect(editionTitle('Игра #5', '5')).toBe('Игра #5');
  expect(editionTitle('Топ 5', '5')).toBe('Топ 5 №5');
  expect(editionTitle('Классика', null)).toBe('Классика');
});

test('все серии «Квиз, плиз!» дают разные очные черновики после выбора даты', () => {
  const defaults = { ...data.defaults, minToBook: 2, capacity: 6, showPrice: true, showAddress: true };
  const { choices, places } = seriesChoices('СПб', defaults);
  const games = choices.filter(c => c.game.organizer === 'Квиз, плиз!');
  expect(new Set(games.map(c => c.group)).size).toBe(6);
  expect(games).toHaveLength(37);
  expect(new Set(games.map(c => c.label)).size).toBe(games.length);
  expect(places.filter(v => v.name === 'Токио-City').map(v => v.address)).toEqual([
    'Невский проспект, 71/1', 'Большой проспект Петроградской стороны, 30',
  ]);
  for (const { game, label } of games) {
    const form = initialForm(data, undefined, game);
    expect(form).toMatchObject({ title: label, day: '', number: '', organizerUrl: '', organizerLimit: '' });
    const { fields, errors } = readForm({ ...form, startsAt: '2099-12-29T' + form.clock }, data);
    expect(errors, label).toEqual({});
    expect(fields).toMatchObject({
      series: game.series, league: game.league || null, format: 'OFFLINE', minToBook: 2, capacity: 6,
      venue: game.venue.name, address: game.venue.address, price: game.price,
    });
  }
});

test('избранное заменяет только совпадающие серию и лигу «Квиз, плиз!»', () => {
  const defaults = { ...data.defaults, showPrice: true, showAddress: true };
  const starters = seriesChoices('СПб', defaults).choices;
  const top = starters.find(c => c.game.series === 'Азарт')!.game;
  const regular = { ...top, league: '', title: 'Открытый турнир' };
  const recent = { ...top, league: 'топ-лига', title: 'Финал', startTime: '20:00' };
  const selected = seriesChoices('СПб', defaults, [regular, recent]).choices.filter(c => c.game.series === 'Азарт');
  expect(selected.map(c => c.game)).toEqual([regular, recent]);
  const other = seriesChoices('СПб', defaults, [regular]).choices.filter(c => c.game.series === 'Азарт');
  expect(other.map(c => c.game)).toEqual([regular, top]);
});

test('командное время и календарный год не зависят от сезона или зоны браузера', () => {
  const { fields, errors } = readForm(online, data);
  expect(errors).toEqual({});
  expect(fields).toMatchObject({
    startsAt: '2099-12-29T17:00:00.000Z', address: null, instructions: online.instructions,
    price: { unit: 'UNKNOWN', amountKopecks: null },
  });
  expect(readForm({ ...online, instructions: ' ' }, data).errors.instructions).toBeTruthy();
  expect(toInstant('2026-03-29T02:30', 'Europe/Berlin')).toBeNull();
  const period = schedulePeriod('2026-03-25', 'Europe/Berlin');
  expect(period.weeks.map(week => week.length)).toEqual([5, 7, 2]);
  expect(period.from).toBe('2026-03-24T23:00:00.000Z');
  expect(period.to).toBe('2026-04-07T22:00:00.000Z');
});

test('условия оплаты сохраняются отдельно в копейках, без округления неверного ввода', () => {
  const { fields } = readForm({
    ...online, unit: 'PER_TEAM', amount: '2100,50', sourceText: 'Цена команды',
    kind: 'MIN_ORDER', extraAmount: '500', description: 'Минимальный заказ',
  }, data);
  expect(fields.price).toEqual({
    unit: 'PER_TEAM', amountKopecks: 210050, sourceText: 'Цена команды',
    extra: { kind: 'MIN_ORDER', amountKopecks: 50000, unit: 'PER_PERSON', description: 'Минимальный заказ' },
  });
  expect(readForm({ ...online, unit: 'PER_PERSON', amount: '5.009' }, data).errors.amount).toBeTruthy();
  expect(readForm({ ...online, unit: 'FREE' }, data).fields.price?.amountKopecks).toBe(0);
});

test('нельзя назначить постороннего, обойти лимит или подать заявку после старта', () => {
  const { errors } = readForm({
    ...online, captainId: me.teams[1].memberId, minToBook: '0', capacity: '9', organizerLimit: '8',
    bookingDeadlineAt: online.startsAt,
  }, data);
  expect(Object.keys(errors).sort()).toEqual(['bookingDeadlineAt', 'capacity', 'captainId', 'minToBook']);
});
