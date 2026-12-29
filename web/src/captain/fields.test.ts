import { expect, test } from 'vitest';
import { leagueOptions, relatedOptions } from './options';
import { starterSeries } from './series';
import { calendarMonth, displayValue, inputValue, isDay, isTime, toInstant } from './time';

test('лиги из афиши и избранного объединяются с известными без повторов', () => {
  const leagues = leagueOptions(['Летняя лига', '  летняя  ЛИГА ', 'первая лига', null, '']);
  expect(leagues).toContain('ТОП-ЛИГА');
  expect(leagues).toContain('Киберлига');
  expect(leagues.filter(name => /летняя/i.test(name))).toEqual(['Летняя лига']);
  expect(leagues.filter(name => /первая/i.test(name))).toHaveLength(1);
  expect(leagues).not.toContain('');
});

test('организатор ограничивает обе подсказки, включая одноимённые серии и лиги без привязки', () => {
  const rows = [
    { organizer: 'Jack Quiz', series: 'Классика', league: 'Городская' },
    { organizer: 'Jack Quiz', series: 'Своя игра', league: null },
    { organizer: 'Квиз, плиз!', series: 'Классика', league: 'Весенняя' },
    { organizer: null, series: 'Без организатора', league: 'Летняя' },
    ...starterSeries,
  ];
  const jack = relatedOptions('  JACK   quiz ', rows, ['Избранная']);
  expect(jack.series).toContain('Визуальный Свояк');
  expect(jack.series).toContain('Своя игра');
  expect(jack.series.filter(s => s === 'Классика')).toHaveLength(1);
  expect(jack.series).not.toContain('Караоке');
  expect(jack.league).toEqual(['Городская']);
  expect(relatedOptions('Квиз, плиз!', rows).league).toEqual(['Весенняя', 'ТОП-ЛИГА']);
  expect(relatedOptions('60 секунд', rows).league).toContain('Первая лига');
  expect(relatedOptions('Новый клуб', rows)).toEqual({ series: [], league: [] });
  expect(relatedOptions('', rows, ['Избранная']).league).toContain('Избранная');
  expect(relatedOptions('Сквиз', [{ organizer: 'Squiz', series: 'Музыка', league: null }]).series)
    .toEqual(['Музыка']);
});

test('ввод даты и времени сохраняет день, год и минуты с полуночи', () => {
  for (const [iso, text] of [
    ['2027-01-02', '02.01.2027'], ['2028-02-29T00:05', '29.02.2028 00:05'], ['23:59', '23:59'], ['', ''],
  ]) {
    expect(displayValue(iso)).toBe(text);
    expect(inputValue(text)).toBe(iso);
  }
  expect(isDay('2028-02-29')).toBe(true);
  expect(isDay('2027-02-29')).toBe(false);
  expect(isDay('2026-13-01')).toBe(false);
  expect(isTime('00:00')).toBe(true);
  expect(isTime('24:00')).toBe(false);
  expect(isTime('23:60')).toBe(false);
  expect(toInstant('2026-12-29T24:00', 'Europe/Moscow')).toBeNull();
  expect(toInstant('2026-12-29T00:05', 'Europe/Moscow')).toBe('2026-12-28T21:05:00.000Z');
});

test('в календаре понедельник первый, воскресенье седьмое, декабрь сменяется январём', () => {
  expect(calendarMonth('2026-06')).toMatchObject({ column: 1, count: 30 });
  expect(calendarMonth('2026-02')).toMatchObject({ column: 7, count: 28 });
  expect(calendarMonth('2028-02').count).toBe(29);
  expect(calendarMonth('2026-12').next).toBe('2027-01');
  expect(calendarMonth('2027-01').previous).toBe('2026-12');
});
