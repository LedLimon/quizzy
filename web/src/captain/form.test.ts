import { expect, test } from 'vitest';
import me from '../../../contracts/examples/me.json';
import { initialForm, readForm } from './form';
import type { EditorData } from './form';
import { pinPeriod, toInstant } from './time';

const data: EditorData = {
  team: { ...me.teams[0], role: 'CAPTAIN' },
  members: [{ memberId: me.teams[0].memberId, displayName: me.teams[0].displayName }], templates: [],
  defaults: {
    minToBook: 4, capacity: 8, deadlineMinutesBeforeStart: null, waitlistEnabled: true,
    reminders: { localTime: '12:00', dayBefore: false, twoHoursBefore: false },
    showAddress: true, showPrice: true,
  },
};
const online = {
  ...initialForm(data), title: 'Кино', startsAt: '2099-12-29T20:00', season: 'Зима 2100',
  format: 'ONLINE' as const, instructions: 'Смотрите ссылку в чате', address: 'Не показывать',
};

test('командное время и календарный год не зависят от сезона или зоны браузера', () => {
  const { fields, errors } = readForm(online, data);
  expect(errors).toEqual({});
  expect(fields).toMatchObject({
    startsAt: '2099-12-29T17:00:00.000Z', address: null, instructions: online.instructions,
    price: { unit: 'UNKNOWN', amountKopecks: null },
  });
  expect(readForm({ ...online, instructions: ' ' }, data).errors.instructions).toBeTruthy();
  expect(toInstant('2026-03-29T02:30', 'Europe/Berlin')).toBeNull();
  const period = pinPeriod('2026-03-25', 'Europe/Berlin');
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
