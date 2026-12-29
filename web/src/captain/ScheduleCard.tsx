import { useLayoutEffect, useRef } from 'react';
import type { ReactNode } from 'react';
import type { Schema } from '../api/client';
import { GameArt } from '../shared/GameArt';
import { Icon } from '../shared/Icon';
import { GameConditions, MissingConditions, overlaps } from './SchedulePreview';
import { editionTitle } from './series';
import { localTime } from './time';

type Game = Schema['Game'];
type Props = {
  game: Game;
  games: Game[];
  zone: string;
  expanded: boolean;
  toggle: () => void;
  selected: boolean;
  select: (checked: boolean) => void;
  edit: () => void;
  cancel: () => void;
  children?: ReactNode;
};

function BookingBadge({ game }: { game: Game }) {
  const { bookingStatus, bookingAtRisk, minToBook, roster } = game;
  if (bookingStatus === 'CONFIRMED') return <span className="cap-badge booked"><Icon name="check" size={15} />Бронь есть</span>;
  if (bookingStatus === 'REQUESTED') return <span className="cap-badge waiting"><Icon name="clock" size={15} />Ждём ответ</span>;
  if (bookingStatus === 'DECLINED') return <span className="cap-badge declined"><Icon name="decline" size={15} />Получен отказ</span>;
  if (bookingAtRisk) return <span className="cap-badge urgent">
    <Icon name="alert" size={15} />Бронь под вопросом
  </span>;
  if (roster.mainCount >= minToBook) return <span className="cap-badge">Минимум набран</span>;
  return <span className="cap-badge">Нет заявки</span>;
}

export function ScheduleCard({ game, games, zone, expanded, toggle, selected, select, edit, cancel, children }: Props) {
  const { conditions: c, timeZone, roster, captain, actions } = game;
  const draft = game.status === 'DRAFT';
  const date = new Date(c.startsAt).toLocaleDateString('ru-RU', {
    weekday: 'short', day: 'numeric', month: 'short', timeZone,
  });
  const local = localTime(c.startsAt, timeZone);
  const title = editionTitle(c.title, c.number) || 'Без названия';
  const venue = c.format === 'ONLINE' ? 'Онлайн' : c.venue;
  const trigger = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (!expanded) return;
    const button = trigger.current!;
    button.focus({ preventScroll: true });
    button.closest('article')?.scrollIntoView({ block: 'start' });
  }, [expanded]);

  return <article className="schedule-card" data-expanded={expanded}>
    <h3>
      <button className="schedule-toggle" ref={trigger} aria-expanded={expanded} onClick={toggle}>
        <GameArt conditions={c} city={game.city} />
        <span>{title}
          <small><time dateTime={local.slice(0, 10)}>{date} · {local.slice(11)}</time>
            {timeZone !== zone && ' · ' + timeZone}{venue && ' · ' + venue}</small>
        </span>
        <Icon name="down" size={20} />
      </button>
    </h3>
    <div className="schedule-meta">
      {expanded ? <small>Капитан · {captain?.displayName ?? 'Не назначен'}</small>
        : draft ? <span className="cap-badge">Черновик{game.bookingStatus === 'CONFIRMED' && ' · бронь есть'}</span>
        : <BookingBadge game={game} />}
      {draft ? <label className="cap-check">
        <input type="checkbox" aria-label={'К публикации · ' + title} checked={selected} onChange={event => select(event.target.checked)} />
        К публикации
      </label> : <span className="schedule-count" aria-label={'Состав ' + roster.mainCount + ' из ' + roster.capacity +
        (roster.waitingCount ? ', резерв ' + roster.waitingCount : '')}>
        <Icon name="people" size={16} />{roster.mainCount}/{roster.capacity}{roster.waitingCount > 0 && ' +' + roster.waitingCount}
      </span>}
    </div>
    {!captain && !expanded && <p className="warning">Капитан не назначен</p>}
    {draft && <MissingConditions conditions={c} />}
    {overlaps(game, games) && <strong className="warning">Пересечение по времени</strong>}
    {expanded && <div className="schedule-body cap-stack">
      {children ?? <>
        <GameConditions game={game} />
        <p>Состав {roster.mainCount}/{roster.capacity} · минимум {game.minToBook} · резерв {game.waitlistEnabled ? roster.waitingCount : 'выключен'}</p>
        {draft && actions.canManage && <button className="action" onClick={edit}>Изменить</button>}
        {!draft && actions.canCancel && <button className="cap-error" onClick={cancel}>Отменить игру</button>}
      </>}
    </div>}
  </article>;
}
