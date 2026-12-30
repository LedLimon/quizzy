import type { Schema } from '../src/api/client';
import { normalized } from '../src/captain/series';
import { localTime, schedulePeriod, toInstant } from '../src/captain/time';
import profile from '../../contracts/examples/me.json';
import full from '../../contracts/examples/game.json';
import finished from '../../contracts/examples/archived-game.json';
import cancelled from '../../contracts/examples/cancelled-game.json';

export type Team = Schema['Membership'];
export type Match = {
  game: Schema['Game'];
  management: Schema['Management'];
  lineup: Schema['Lineup'];
  showPrice: boolean;
  showAddress: boolean;
  offers: Schema['SeatOffer'][];
};
export const [north, bridges] = profile.teams as Team[];
export const teams = [north, bridges];
export const now = () => new Date().toISOString();
export const id = () => crypto.randomUUID();
const city = 'Санкт-Петербург';
const zone = north.timeZone;
const today = localTime(Date.now(), zone).slice(0, 10);
const nextWeek = schedulePeriod(today, zone).weeks[1];
const start = (day: string) => toInstant(day + 'T19:30', zone)!;
const date = (offset: number) => start(new Date(Date.parse(today) + offset * 86400000).toISOString().slice(0, 10));
const ticket: Schema['Price'] = { unit: 'PER_PERSON', amountKopecks: 70000, extra: null, sourceText: null };

export const settings: Schema['Settings'] = {
  city, timeZone: zone, version: 1, providers: [], favoriteOrganizers: ['60 секунд'], favoriteLeagues: [],
  defaults: { minToBook: 4, capacity: 8, deadlineMinutesBeforeStart: null, waitlistEnabled: true,
    showPrice: true, showAddress: true, reminders: full.management.reminders },
  pin: { canPin: true, status: 'DELIVERED', scheduleRevision: 1, renderedRevision: 1, lastSuccessAt: now() },
};

const players = [...full.lineup.main, ...full.lineup.waitlist];
export const members: Schema['Member'][] = players.flatMap(p => p.memberId ? [{
  memberId: p.memberId, displayName: p.displayName, version: 1, role: p.displayName === 'Гера' ? 'ADMIN' : 'PLAYER',
}] : []);
members.push({ memberId: id(), displayName: 'Надя', role: 'PLAYER', version: 1 });

function conditions(title: string, organizer: string, startsAt: string): Schema['Conditions'] {
  return {
    title, organizer, series: title, league: null, number: null, season: null, startsAt, endsAt: null,
    format: 'OFFLINE', venue: 'BarBQ Night', address: 'ул. Ломоносова, 16', instructions: null,
    price: ticket, organizerUrl: null, organizerLimit: 8,
  };
}

const league: Schema['Conditions'] = {
  ...conditions('Первая лига', '60 секунд', date(3)), league: 'Первая лига', series: 'Классика',
  number: '4', venue: 'ЕдаВеда', address: 'Петроградская наб., 20', price: full.game.conditions.price as Schema['Price'],
  organizerUrl: 'https://club60sec.ru/quizgames/schedule/71/', organizerLimit: 6,
};
export const catalog: Schema['CatalogEvent'][] = [
  { ...league, startsAt: start(nextWeek[1]), number: '5' },
  { ...conditions('Музыка нулевых', 'Шейкер Квиз', start(nextWeek[3])), organizerUrl: 'https://spb.shakerquiz.ru/' },
  { ...conditions('Кино и сериалы', 'Squiz', start(nextWeek[5])), organizerUrl: 'https://spb.squiz.ru/schedule' },
].map(c => ({
  catalogEventId: id(), version: 1, conditions: c, timeZone: zone, sourceUrls: [c.organizerUrl!],
  favorite: false, selectedGameId: null, status: 'ACTIVE', warnings: [],
}));

export function newMatch(team: Team, c: Schema['Conditions'], defaults = settings.defaults): Match {
  const capacity = Math.min(defaults.capacity, c.organizerLimit ?? Infinity);
  const deadline = defaults.deadlineMinutesBeforeStart;
  return {
    game: {
      teamId: team.teamId, teamName: team.teamName, gameId: id(), timeZone: team.timeZone, city: settings.city,
      status: 'DRAFT', conditions: { ...c }, captain: { memberId: team.memberId, displayName: team.displayName },
      bookingStatus: 'NOT_REQUESTED', confirmedSeats: null, bookingAtRisk: false,
      minToBook: Math.min(defaults.minToBook, capacity), waitlistEnabled: defaults.waitlistEnabled,
      roster: { capacity, mainCount: 0, waitingCount: 0, availableSeats: 0, canWaitlist: false }, rosterVersion: 0, version: 1,
      actions: { canJoin: false, canLeave: false, canManage: true, canCancel: false, canRemind: false, warnBeforeLeave: false },
      estimate: null, note: null, result: null, myRegistration: null, canEditResult: false,
      archivedAt: null, cancellationReason: null,
    },
    management: { capacity, prebooked: false, reminders: defaults.reminders, catalogEventId: null,
      bookingUpdatedAt: null, bookingUpdatedBy: null,
      bookingDeadlineAt: deadline ? new Date(Date.parse(c.startsAt) - deadline * 60000).toISOString() : null },
    lineup: { main: [], waitlist: [] }, offers: [], showPrice: defaults.showPrice, showAddress: defaults.showAddress,
  };
}

function sample(team: Team, c: Schema['Conditions'], main: string[], waitlist: string[] = []) {
  const match = newMatch(team, c);
  const person = (displayName: string) => ({
    displayName, registrationId: id(), memberId: displayName === team.displayName ? team.memberId
      : team === north ? members.find(m => m.displayName === displayName)?.memberId ?? null : id(),
  });
  match.lineup = { main: main.map(person), waitlist: waitlist.map(person) };
  match.game.status = 'PUBLISHED';
  if (team === bridges) match.game.captain = cancelled.game.captain;
  return match;
}

const first = sample(north, { ...conditions('Визуальный Свояк', 'Jack Quiz', date(2)), number: '49' },
  ['Дима', 'Юля', 'Петя', 'Саша', 'Гера', 'Оля'], ['Лена']);
first.game.bookingStatus = 'CONFIRMED';
first.game.confirmedSeats = 6;
first.game.captain = { memberId: members.find(m => m.displayName === 'Гера')!.memberId!, displayName: 'Гера' };
const other = sample(bridges, league, ['Таня', 'Ева', 'Рома', 'Олег', 'Аня', 'Саша'], ['Дима']);
other.game.bookingStatus = 'CONFIRMED';
const tonight = new Date(Date.now() + 6 * 3600000);
tonight.setUTCMinutes(30, 0, 0);
const music = sample(bridges, { ...conditions('Угадай мелодию', 'Квиз-клуб', tonight.toISOString()), icon: 'music' },
  ['Таня', 'Ева', 'Рома'], ['Дима']);
music.management.capacity = 4;
music.game.bookingStatus = 'REQUESTED';
export const matches = [first, sample(north, league, ['Гера', 'Петя', 'Юля', 'Надя']), other, music];

function past(source: typeof finished | typeof cancelled, days: number) {
  const detail = structuredClone(source) as Schema['GameDetail'];
  const { game, snapshot } = detail;
  game.gameId = id();
  game.conditions.startsAt = date(-days);
  game.conditions.season = null;
  snapshot!.frozenAt = game.conditions.startsAt;
  game.archivedAt = new Date(Date.parse(game.conditions.startsAt) + 3 * 3600000).toISOString();
  if (game.result) game.result.updatedAt = date(-days + 1);
  return detail;
}
const recent = past(finished, 3);
recent.game.result = null;
recent.game.conditions = { ...conditions('Кино и сериалы', 'Квиз, плиз!', date(-3)), icon: 'film' };
const earlier = past(finished, 8);
earlier.game.conditions = { ...league, startsAt: date(-8), number: '3', organizerLimit: 8 };
export const archive = [recent, earlier, past(cancelled, 12)];

// Keep publication order and reusable settings even when a game leaves the schedule.
export const published = [
  ...[earlier, recent].map(({ game }) => ({ ...newMatch(north, game.conditions), game })),
  ...matches,
];

export function publication(batch: Match[], messageId: number): Schema['PublicationRecord'] {
  return {
    teamId: batch[0].game.teamId, publicationId: id(), gameIds: batch.map(m => m.game.gameId), pin: settings.pin,
    delivery: { status: 'DELIVERED', messageId, canSend: true, format: 'rich',
      revision: 1, renderedRevision: 1, lastSuccessAt: now() },
  };
}
export const publications = teams.map((t, i) => publication(matches.filter(m => m.game.teamId === t.teamId), 51 + i));

export function createDraft({ fields, catalogEventId, joinCreator, templateKey }: Schema['CreateDraft']) {
  const event = catalog.find(e => e.catalogEventId === catalogEventId);
  const defaults = templates.find(t => t.key === templateKey)?.defaults ?? settings.defaults;
  const manual = { ...conditions('', '', fields.startsAt!), organizer: null, series: null,
    venue: null, address: null, organizerLimit: null };
  const match = newMatch(north, event?.conditions ?? manual, defaults);
  if (event) {
    match.management.catalogEventId = event.catalogEventId;
    event.selectedGameId = match.game.gameId;
  }
  edit(match, fields);
  if (joinCreator) match.lineup.main.push({ ...full.game.captain, registrationId: id() });
  matches.push(match);
  return match;
}

export function edit(match: Match, fields: Schema['GameFields']) {
  const { game, management } = match;
  const { captainId, capacity, reminders, bookingDeadlineAt, minToBook, waitlistEnabled, bookingStatus,
    confirmedSeats, note, showAddress, showPrice, acceptBelowMinimum, limitCorrectionReason, ...changes } = fields;
  Object.assign(game.conditions, changes);
  if (captainId) game.captain = members.find(m => m.memberId === captainId)!;
  if (capacity !== undefined) management.capacity = capacity;
  if (reminders) management.reminders = reminders;
  if (bookingDeadlineAt !== undefined) management.bookingDeadlineAt = bookingDeadlineAt;
  if (minToBook !== undefined) game.minToBook = minToBook;
  if (waitlistEnabled !== undefined) game.waitlistEnabled = waitlistEnabled;
  if (note !== undefined) game.note = note;
  if (bookingStatus) {
    game.bookingStatus = bookingStatus;
    management.prebooked = bookingStatus === 'CONFIRMED';
    if (!management.prebooked) game.confirmedSeats = null;
  }
  if (confirmedSeats !== undefined) game.confirmedSeats = confirmedSeats;
  if (showAddress !== undefined) match.showAddress = showAddress;
  if (showPrice !== undefined) match.showPrice = showPrice;
  game.version++;
}

export const templates: Schema['Template'][] = [];

// Mirror teams.seriesTitle so the editor can append the next edition number.
function seriesTitle({ title, number }: Schema['Conditions']) {
  const suffix = number?.trim().replace(/^[#№]+/, '').trim();
  if (!suffix || !title.trim().endsWith(suffix)) return title;
  const prefix = title.trim().slice(0, -suffix.length).trim();
  return /[#№]$/.test(prefix) ? prefix.replace(/[#№]+$/, '').trim() || title : title;
}

export function history() {
  const series = new Map<string, Schema['SeriesGame']>();
  for (const { game, management, showPrice, showAddress } of published.toReversed()) {
    const c = game.conditions;
    if (game.teamId !== north.teamId || (game.city && game.city !== settings.city) ||
      !c.organizer || !c.venue || !c.address || c.format !== 'OFFLINE') continue;
    const title = seriesTitle(c);
    const key = [c.organizer, c.series || (c.league ? '' : title), c.league ?? ''].map(normalized).join('/');
    if (series.has(key)) continue;
    const start = Date.parse(c.startsAt);
    series.set(key, {
      title, icon: c.icon ?? undefined, organizer: c.organizer, series: c.series ?? '', league: c.league ?? '',
      season: c.season ?? '', startTime: localTime(start, game.timeZone).slice(-5),
      durationMinutes: c.endsAt ? (Date.parse(c.endsAt) - start) / 60000 : null,
      venue: { name: c.venue, address: c.address }, price: c.price, organizerLimit: c.organizerLimit,
      captainId: game.captain?.memberId ?? null,
      defaults: { minToBook: game.minToBook, capacity: management.capacity, waitlistEnabled: game.waitlistEnabled,
        reminders: management.reminders, showPrice, showAddress,
        deadlineMinutesBeforeStart: management.bookingDeadlineAt ? (start - Date.parse(management.bookingDeadlineAt)) / 60000 : null },
    });
  }
  return [...series.values()];
}
