import type { ReactNode } from 'react';
import { gameKey } from '../api/games';
import type { ScheduleItem } from '../api/games';

const dayMillis = 24 * 60 * 60 * 1000;

export function localDay(date: string | number, timeZone: string) {
  const formatted = new Intl.DateTimeFormat('sv-SE', {
    timeZone, year: 'numeric', month: '2-digit', day: '2-digit',
  }).format(new Date(date));
  return Date.parse(formatted + 'T00:00:00Z');
}

export function weekOffset({ conditions, timeZone }: ScheduleItem['game'], now: number) {
  const today = localDay(now, timeZone);
  const weekday = (new Date(today).getUTCDay() + 6) % 7;
  const monday = today - weekday * dayMillis;
  return Math.floor((localDay(conditions.startsAt, timeZone) - monday) / (7 * dayMillis));
}

export function GameDays({ items, renderCard, now }: {
  items: ScheduleItem[];
  renderCard: (item: ScheduleItem, featured: boolean) => ReactNode;
  now: number;
}) {
  const days = new Map<number, { label: string; items: ScheduleItem[] }>();
  const sorted = items.map(item => ({
    item,
    day: localDay(item.game.conditions.startsAt, item.game.timeZone),
    starts: Date.parse(item.game.conditions.startsAt),
  })).sort((a, b) => a.day - b.day || a.starts - b.starts);

  for (const { item, day } of sorted) {
    const group = days.get(day);
    if (group) {
      group.items.push(item);
      continue;
    }
    const today = localDay(now, item.game.timeZone);
    const relative = day === today ? 'Сегодня' : day === today + dayMillis ? 'Завтра' : '';
    const date = new Intl.DateTimeFormat('ru-RU', {
      timeZone: 'UTC', weekday: relative ? undefined : 'long', month: 'long', day: 'numeric',
    }).format(day);
    days.set(day, { label: relative ? relative + ' · ' + date : date, items: [item] });
  }

  return (
    <div className="game-days">
      {[...days].map(([day, group]) => (
        <section key={day} aria-label={group.label}>
          <h2 className="game-day">{group.label}</h2>
          <ul className="games" aria-label="Расписание">
            {group.items.map(item => (
              <li key={gameKey(item.game)}>
                {renderCard(item, item === sorted[0].item)}
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>
  );
}
