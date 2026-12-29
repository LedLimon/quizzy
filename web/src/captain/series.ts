import type { Schema } from '../api/client';

type Game = Schema['SeriesGame'];
type Venue = Schema['TeamVenue'];
export type SeriesChoice = {
  key: string;
  group: string;
  label: string;
  game: Game;
  fromHistory: boolean;
};

const bar = { name: 'BarBQ Night', address: 'ул. Ломоносова, 16' };
const fasol = { name: 'ФаСоль', address: 'Невский проспект, 46' };
const tokyo = { name: 'Токио-City', address: 'Невский проспект, 71/1' };
const zodchy = { name: 'Зодчий', address: 'ул. Зодчего Росси, 1/3' };
const amra = { name: 'AMRA', address: 'наб. канала Грибоедова, 36, 2 этаж' };
const palma = { name: 'PALMA', address: 'ул. Салова, 61' };
const avenue = { name: 'Авеню 12', address: 'ул. Решетникова, 12, Московский рынок, 2 этаж' };
const puberty = { name: 'Puberty', address: 'Выборгская наб., 47' };
const antresol = { name: 'Антресоль и Перец', address: 'ул. Марата, 1/71' };
const tokyoBolshoy = { name: 'Токио-City', address: 'Большой проспект Петроградской стороны, 30' };
const sauce = { name: 'Соус', address: 'ул. Благодатная, 10, корп. 3' };
const gallery = { name: 'Формула Кино Галерея', address: 'Лиговский проспект, 30, 4 этаж' };
const groodki = { name: 'Groodki', address: 'Невский проспект, 96' };

export const quizPlease = 'Квиз, плиз!';
export const topLeague = 'ТОП-ЛИГА';

type StarterGroup = {
  organizer: string;
  category?: string;
  league?: string;
  games: [series: string, venue?: Venue, rubles?: number, startTime?: string][];
};

// Editable examples, not live listings. Only the organizer, series and league identify a favorite.
const starterGroups: StarterGroup[] = [
  { organizer: 'Jack Quiz', games: [
    ['Классика', bar, 700],
    ['Лайт', fasol, 700],
    ['Блиц', tokyo, 700],
    ['Визуальный Свояк', bar, 700],
    ['Аудиальный Свояк', fasol, 700],
    ['Связки', bar, 700, '13:00'],
    ['Киносет', fasol, 700],
    ['Литература'],
  ] },
  { organizer: quizPlease, category: 'Обо всём и логика', games: [
    ['Классика', zodchy, 700],
    ['Изи', avenue, 800],
    ['Легко и просто', palma, 700, '15:30'],
    ['Включаем логику', groodki, 700],
    ['Телеигры', antresol, 700, '15:00'],
    ['С ответами', gallery, 800],
  ] },
  { organizer: quizPlease, category: 'Кино и музыка', games: [
    ['Кино и музыка', amra, 700],
    ['Кино и музыка · Изи', amra, 700, '15:00'],
    ['Кино и музыка · Посложнее', puberty, 700],
    ['Кино и музыка · 100 вопросов', antresol, 600],
    ['Кино и музыка · Семейная 6+', amra, 700, '15:30'],
    ['Кино и музыка · 90–00-е', puberty],
  ] },
  { organizer: quizPlease, category: 'Кино и сериалы', games: [
    ['Киномания', puberty, 700, '15:30'],
    ['Про кино', sauce, 800],
    ['Топовые фильмы и сериалы', avenue, 800],
    ['Топовые мультики', amra, 700, '15:00'],
    ['Советские комедии', antresol, 700],
    ['Советские мультфильмы', antresol, 700, '15:00'],
  ] },
  { organizer: quizPlease, category: 'Музыка', games: [
    ['Меломания', puberty, 700, '14:00'],
    ['Music Party', tokyoBolshoy, 700],
    ['Угадываем исполнителей', avenue, 700],
    ['Музыкальная битва', avenue, 700],
    ['Караоке', avenue, 700, '19:00'],
    ['Фан-зона', amra, 700, '15:00'],
    ['Бинго, плиз!', sauce, 800],
    ['Старые песни о главном', tokyoBolshoy, 700, '19:00'],
    ['Музыка времён СССР', antresol, 700, '15:00'],
  ] },
  { organizer: quizPlease, category: 'Темы и вечеринки', games: [
    ['Ностальгия', antresol, 700],
    ['Мемы и приколы', zodchy, 700],
    ['Девичник', amra, 1000],
    ['18+', tokyoBolshoy, 800],
    ['Afterparty', amra, 1000],
  ] },
  { organizer: quizPlease, category: 'ТОП-ЛИГА · закрытые игры', league: topLeague, games: [
    ['Телеигры хард', amra, 700],
    ['Over 1000', amra, 700],
    ['Железные яйца', amra, 700],
    ['Большая игра', amra, 800],
    ['Азарт', puberty, 700],
  ] },
];

// Reuse the names without applying the Petersburg venue, price or schedule.
export const starterSeries = starterGroups.flatMap(({ organizer, games, league }) =>
  games.map(([series]) => ({ organizer, series, league: league ?? null })));

export function editionTitle(title: string, number: string | null) {
  const suffix = number?.trim().replace(/^[№#]\s*/, '');
  if (!suffix) return title;
  const name = title.trimEnd();
  if (name.endsWith(suffix) && /[№#]\s*$/.test(name.slice(0, -suffix.length))) return title;
  return title + ' №' + suffix;
}

export function normalized(value: string) {
  return value.trim().replace(/\s+/g, ' ').toLocaleLowerCase('ru');
}

export function seriesChoices(city: string, defaults: Game['defaults'], history: Game[] = [], venues: Venue[] = []) {
  const choices: SeriesChoice[] = [];
  const places = [...venues];
  const add = (game: Game, group: string, fromHistory: boolean) => {
    const name = [game.series, game.league].filter(Boolean).join(' · ') || game.title;
    choices.push({
      key: 'series:' + choices.length, group,
      label: game.organizer + ' · ' + name, game, fromHistory,
    });
    const { venue } = game;
    if (venue.name && !places.some(v => normalized(v.name) === normalized(venue.name) &&
      normalized(v.address) === normalized(venue.address))) places.push(venue);
  };
  for (const game of history) add(game, 'Избранное команды', true);
  if (['санкт-петербург', 'спб'].includes(normalized(city))) {
    for (const { organizer, category, league = '', games } of starterGroups) {
      const group = [organizer, category].filter(Boolean).join(' · ');
      for (const [series, venue, rubles, startTime = '19:30'] of games) {
        if (history.some(h => normalized(h.organizer) === normalized(organizer) &&
          normalized(h.series || h.title) === normalized(series) && normalized(h.league) === normalized(league))) continue;
        add({
          organizer, series, league, title: [organizer, series, league].filter(Boolean).join(' · '),
          season: '', startTime, venue: venue ?? { name: '', address: '' }, durationMinutes: null,
          price: { unit: rubles ? 'PER_PERSON' : 'UNKNOWN', amountKopecks: rubles ? rubles * 100 : null, extra: null, sourceText: null },
          organizerLimit: null, captainId: null, defaults,
        }, group, false);
      }
    }
  }
  return { choices, places };
}
