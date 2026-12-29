import type { Schema } from '../api/client';
import { normalized, quizPlease, topLeague } from './series';

export const providerNames: Record<string, string> = {
  club60: '60 секунд', shakerquiz: 'Шейкер Квиз', squiz: 'Squiz',
  albertparty: 'Эйнштейн Party', ligaindigo: 'Лига Индиго', findquiz: 'FindQuiz',
};

type Names = (string | null | undefined)[];
export type SeriesInfo = Pick<Schema['Conditions'], 'organizer' | 'series' | 'league'>;

const aliases = new Map([
  ['сквиз', providerNames.squiz],
  ['shaker quiz', providerNames.shakerquiz],
  ['эйнштейн пати', providerNames.albertparty],
]);

export function organizerKey(name: string | null) {
  const key = normalized(name ?? '');
  const alias = aliases.get(key);
  return alias ? normalized(alias) : key;
}

export function matchesOrganizer(name: string | null, query: string, exact: boolean) {
  const key = organizerKey(name);
  if (exact) return key === organizerKey(query);
  if (key.includes(organizerKey(query))) return true;
  for (const [alias, canonical] of aliases) {
    if (key === normalized(canonical) && alias.includes(normalized(query))) return true;
  }
  return false;
}

export function hasName(names: string[], value: string) {
  const key = normalized(value);
  return names.some(name => normalized(name) === key);
}

export function uniqueNames(values: Names, keyOf = normalized) {
  const names = new Map<string, string>();
  for (const value of values) {
    const name = value?.trim();
    if (!name) continue;
    const key = keyOf(name);
    if (!names.has(key)) names.set(key, name);
  }
  return [...names.values()];
}

const clubLeagues = ['Высшая лига', 'Первая лига', 'Открытая лига', 'Киберлига'];

export function leagueOptions(values: Names, organizer = '') {
  const key = organizerKey(organizer);
  return uniqueNames([...values,
    ...(!key || key === organizerKey(providerNames.club60) ? clubLeagues : []),
    ...(!key || key === organizerKey(quizPlease) ? [topLeague] : []),
  ]);
}

export function relatedOptions(organizer: string, rows: SeriesInfo[], favorites: string[] = []) {
  const key = organizerKey(organizer);
  const matching = key ? rows.filter(row => organizerKey(row.organizer) === key) : rows;
  return {
    series: uniqueNames(matching.map(row => row.series)),
    // A favorite name alone does not tell us who runs the league.
    league: leagueOptions([...(key ? [] : favorites), ...matching.map(row => row.league)], organizer),
  };
}

export function organizerOptions(values: Names) {
  const { club60, shakerquiz, squiz, albertparty, ligaindigo } = providerNames;
  return uniqueNames([...values, club60, quizPlease, 'Jack Quiz', shakerquiz, squiz, albertparty, ligaindigo], organizerKey);
}

export function cityOptions(values: Names) {
  return uniqueNames([...values, 'Санкт-Петербург', 'Москва', 'Волгоград', 'Воронеж', 'Екатеринбург', 'Казань', 'Краснодар', 'Красноярск',
    'Нижний Новгород', 'Новосибирск', 'Омск', 'Пермь', 'Ростов-на-Дону', 'Самара', 'Уфа', 'Челябинск']);
}
