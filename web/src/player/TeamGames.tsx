import { useState } from 'react';
import type { ComponentProps, ReactNode } from 'react';
import { activeRegistration, hasFreeSeat } from '../api/games';
import type { ScheduleItem } from '../api/games';
import { StateMessage } from '../shared/StateMessage';
import { Icon } from '../shared/Icon';
import { GameDays, weekOffset } from './GameDays';

type Week = 'all' | 'current' | 'next';
const weeks: { id: Week; label: string }[] = [
  { id: 'all', label: 'Все даты' },
  { id: 'current', label: 'Эта неделя' },
  { id: 'next', label: 'Следующая неделя' },
];

export function TeamGames({ items, renderCard, now, teamId, resetTeam, hidden, children }: {
  children: ReactNode;
  items?: ScheduleItem[];
  renderCard: ComponentProps<typeof GameDays>['renderCard'];
  now: number;
  teamId: string;
  resetTeam: () => void;
  hidden: boolean;
}) {
  const [week, setWeek] = useState<Week>('all');
  const [available, setAvailable] = useState(false);
  const [notJoined, setNotJoined] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const count = Number(week !== 'all') + Number(available) + Number(notJoined);
  const visible = items?.filter(({ game }) => {
    if (week !== 'all' && weekOffset(game, now) !== (week === 'current' ? 0 : 1)) return false;
    if (available && !hasFreeSeat(game, now)) return false;
    return !notJoined || !activeRegistration(game);
  });

  function reset() {
    setWeek('all');
    setAvailable(false);
    setNotJoined(false);
    resetTeam();
  }

  if (hidden) return children;
  return (
    <>
      <button type="button" className="filter-toggle" aria-expanded={expanded} aria-controls="game-filters"
        onClick={() => setExpanded(!expanded)}>
        <Icon name="filter" />Фильтры{count > 0 && <span>{count}</span>}
      </button>
      <div id="game-filters" hidden={!expanded} className="game-filters" aria-label="Фильтры расписания" role="group">
        <div className="game-filter-row" aria-label="Неделя" role="group">
          {weeks.map(({ id, label }) => (
            <button type="button" key={id} aria-pressed={week === id} onClick={() => setWeek(id)}>{label}</button>
          ))}
        </div>
        <div className="game-filter-row">
          <button type="button" aria-pressed={available} onClick={() => setAvailable(!available)}>Есть места</button>
          <button type="button" aria-pressed={notJoined} onClick={() => setNotJoined(!notJoined)}>Я не записан</button>
        </div>
      </div>
      {children}
      {visible && (visible.length > 0
        ? <GameDays items={visible} renderCard={renderCard} now={now} />
        : <StateMessage kind="empty" title="Пока нет доступных игр" action={
          teamId || week !== 'all' || available || notJoined ? { label: 'Сбросить фильтры', onClick: reset } : undefined
        } />)}
    </>
  );
}
