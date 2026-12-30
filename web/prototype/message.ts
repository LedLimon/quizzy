import type { Schema } from '../src/api/client';
import { organizerKey } from '../src/captain/options';
import { editionTitle } from '../src/captain/series';
import { localTime } from '../src/captain/time';
import type { Match } from './model';

const coverNames = new Map([
  ['60 секунд', 'club60'], ['шейкер квиз', 'shakerquiz'], ['squiz', 'squiz'],
  ['эйнштейн party', 'albertparty'], ['лига индиго', 'ligaindigo'], ['квиз, плиз!', 'quizplease'],
]);

function coverFor({ city, conditions: c }: Schema['Game']) {
  if (c.icon) return c.icon;
  const name = organizerKey(c.organizer);
  if (name === 'jack quiz' && /^(санкт-петербург|спб)$/i.test(city ?? '')) return 'jackquiz';
  return coverNames.get(name) ?? 'bulb';
}

function price({ unit, amountKopecks }: Schema['Price'] | Schema['Extra']) {
  if (unit === 'FREE') return 'Бесплатно';
  if (amountKopecks === null) return 'Уточняется';
  const amount = (amountKopecks / 100).toFixed(amountKopecks % 100 ? 2 : 0).replace('.', ',');
  return amount + ' ₽' + (unit === 'PER_TEAM' ? ' за команду' : unit === 'PER_PERSON' ? ' с человека' : '');
}

function names(players: Schema['Participant'][]) {
  return players.length ? ' · ' + players.map(p => p.displayName + (p.memberId ? '' : ' · легионер')).join(', ') : '';
}

// The chat and the captain's preview share one PinCard per game, as in telegram.Render.
export function message(batch: Match[]) {
  const games = batch.map(m => m.game);
  const pinCards: NonNullable<Schema['Preview']['pinCards']> = [];
  let previous: string | undefined;
  for (const { game: g, lineup, showAddress, showPrice } of batch) {
    const { conditions: c, timeZone, roster: r } = g;
    const cover = coverFor(g);
    let title = editionTitle(c.title, c.number);
    if (c.organizer && !title.toLowerCase().includes(c.organizer.toLowerCase())) {
      title = c.organizer + ' · ' + title;
    }
    const start = new Date(c.startsAt);
    const date = start.toLocaleDateString('ru-RU', { timeZone, weekday: 'short', day: 'numeric', month: 'long' });
    const year = localTime(start.getTime(), timeZone).slice(0, 4);
    const when = date[0].toUpperCase() + date.slice(1) + (localTime(Date.now(), timeZone).startsWith(year) ? '' : ' ' + year);
    const lines: { bold?: string; text?: string }[] = [
      { bold: title }, { bold: '📅 ' + when + ' · ' + localTime(c.startsAt, timeZone).slice(-5) },
    ];
    lines.push({ text: c.format === 'ONLINE' ? '💻 Онлайн' : '📍 ' + [c.venue, showAddress && c.address].filter(Boolean).join(' · ') });
    if (showPrice) {
      lines.push({ text: '🎟️ ' + price(c.price) });
      const extra = c.price.extra;
      if (extra) lines.push({ text: '🍽️ ' + extra.description + ' ' + price(extra) });
    }
    if (g.captain) lines.push({ text: '👤 Капитан ' + g.captain.displayName });
    const future = start.getTime() > Date.now();
    const status = !future ? '▶️ Игра идёт' : {
      DECLINED: '⛔ В брони отказано, запись приостановлена', REQUESTED: '⏳ Ждём ответа по брони',
      CONFIRMED: '✅ Бронь подтверждена', NOT_REQUESTED: g.bookingAtRisk ? '⚠️ Бронь под вопросом' : '',
    }[g.bookingStatus];
    if (status) lines.push({ text: status });
    const join = future && (r.availableSeats > 0 || r.canWaitlist);
    lines.push({ bold: 'Состав ', text: r.mainCount + '/' + r.capacity + names(lineup.main) });
    if (join && r.mainCount < r.capacity) lines.push({ text: 'Свободных мест · ' + r.availableSeats });
    if (r.waitingCount) lines.push({ text: 'Резерв · ' + r.waitingCount + names(lineup.waitlist) });
    else if (!join || !r.availableSeats) {
      lines.push({ text: !g.waitlistEnabled ? 'Резерв выключен' : join ? 'Резерв открыт' : 'Резерв · 0' });
    }
    const buttons = [];
    if (join) buttons.push(r.canWaitlist ? 'В резерв' : 'Записаться');
    if (future) buttons.push('Выписаться');
    pinCards.push({ lines, buttons, cover: cover === previous ? undefined : cover });
    previous = cover;
  }
  if (!games.length) pinCards.push({ lines: [{ bold: 'Запись закрыта' }] });
  const pinText = pinCards.map(c => c.lines.map(l => (l.bold ?? '') + (l.text ?? '')).join('\n')).join('\n\n');
  return { games, pinText, pinCards, pinSize: { format: 'rich' as const, used: [...pinText].length, limit: 32768 } };
}
