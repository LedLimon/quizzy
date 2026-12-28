import type { ReactNode } from 'react';
import type { Schema } from '../api/client';
import { Icon } from './Icon';
import bulb from './quiz-bulb.svg';

const booking = {
  CONFIRMED: 'Бронь подтверждена',
  DECLINED: 'Отказ в брони',
  REQUESTED: 'Заявка отправлена',
  NOT_REQUESTED: 'Брони пока нет',
};

function registration(game: Schema['Game']) {
  if (game.status === 'CANCELLED') return { label: 'Игра отменена', icon: 'alert' } as const;
  if (game.myRegistration?.status === 'MAIN') return { label: 'В составе', icon: 'check' } as const;
  if (game.myRegistration?.status === 'WAITLIST') return { label: 'В резерве', icon: 'clock' } as const;
  if (!game.actions.canJoin) return { label: 'Запись закрыта', icon: 'alert' } as const;
  if (game.roster.mainCount >= game.roster.capacity) return { label: 'Есть резерв', icon: 'clock' } as const;
  return { label: 'Есть места', icon: 'check' } as const;
}

function amountText(unit: Schema['Price']['unit'], amountKopecks: number | null) {
  if (unit === 'FREE') return 'Бесплатно';
  if (amountKopecks === null || unit === 'UNKNOWN') return 'Цена уточняется';
  return `${(amountKopecks / 100).toLocaleString('ru-RU')} ₽ ${unit === 'PER_PERSON' ? 'с человека' : 'за команду'}`;
}

function priceText({ sourceText, unit, amountKopecks, extra }: Schema['Price']) {
  if (sourceText) return sourceText;
  const base = amountText(unit, amountKopecks);
  if (!extra) return base;
  const label = extra.description ?? (extra.kind === 'DEPOSIT' ? 'Депозит' : extra.kind === 'MIN_ORDER' ? 'Минимальный заказ' : 'Доплата');
  return `${base} · ${label} ${amountText(extra.unit, extra.amountKopecks)}`;
}

function routeUrl({ format, address }: Schema['Conditions']) {
  return format !== 'ONLINE' && address
    ? 'https://yandex.ru/maps/?mode=routes&rtext=~' + encodeURIComponent(address)
    : undefined;
}

export function GameCard({ game, featured, overlap, onOpen, onShowOverlap, details, manage, action }: {
  game: Schema['Game'];
  featured?: boolean;
  overlap?: string;
  onOpen?: () => void;
  onShowOverlap?: () => void;
  details?: Schema['GameDetail'];
  manage?: ReactNode;
  action?: ReactNode;
}) {
  const { conditions, timeZone } = game;
  const startsAt = new Date(conditions.startsAt);
  const date = startsAt.toLocaleDateString('ru-RU', { day: 'numeric', month: 'long', timeZone });
  const time = startsAt.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit', timeZone });
  const status = registration(game);
  const location = conditions.format === 'ONLINE' ? 'Онлайн' : [conditions.venue, conditions.address].filter(Boolean).join(' · ');
  const route = routeUrl(conditions);
  const position = game.status === 'PUBLISHED' && game.myRegistration?.status === 'WAITLIST' ? game.myRegistration.position : null;

  return (
    <article className={featured ? 'ticket ticket-featured' : 'ticket'}>
      <div className="ticket-main">
        <time dateTime={conditions.startsAt}>{date} · {time} · {timeZone}</time>
        <div className="ticket-heading">
          <div>
            <h3>{onOpen ? <button className="game-title" type="button" onClick={onOpen}>{conditions.title}</button> : conditions.title}</h3>
            <p className="team"><Icon name="star" size={14} />{game.teamName}</p>
          </div>
          {featured && <img src={bulb} width="82" height="82" alt="" />}
        </div>
        {location && <p className="ticket-detail"><Icon name="map" />{location}</p>}
        <p className="ticket-detail"><Icon name="ticket" />{priceText(conditions.price)}</p>
        {game.actions.canManage && onOpen && <p className="team">Доступно управление игрой</p>}
        {overlap && <p className="warning"><Icon name="alert" size={16} />{overlap}</p>}
        {overlap && onShowOverlap && <button className="game-text-action" type="button" onClick={onShowOverlap}>Показать обе игры</button>}
      </div>
      <div className="ticket-foot">
        <p className="game-status" data-status={status.icon}>
          <Icon name={status.icon} size={16} /><span>{status.label}</span>{position && <span>№{position}</span>}
        </p>
        <p className="booking-status">{booking[game.bookingStatus]}</p>
      </div>
      {details && <GameDetails details={details} route={route} />}
      {(action || manage || (!details && route && !game.actions.canJoin && !game.actions.canLeave)) && (
        <div className="card-actions">
          {action ?? (!details && route && <a className="game-link action" href={route} target="_blank" rel="noreferrer">Маршрут</a>)}
          {manage}
        </div>
      )}
    </article>
  );
}

function GameDetails({ details, route }: { details: Schema['GameDetail']; route?: string }) {
  const { game, lineup } = details;
  const { conditions } = game;
  const organizer = conditions.organizerUrl?.startsWith('https://') ? conditions.organizerUrl : undefined;
  return (
    <div className="game-details">
      {game.captain && <p>Капитан · {game.captain.displayName}</p>}
      {game.confirmedSeats !== null && <p>Подтверждённых мест · {game.confirmedSeats}</p>}
      {game.bookingAtRisk && <p className="warning">Бронь под угрозой</p>}
      {game.cancellationReason && <p className="warning">{game.cancellationReason}</p>}
      {conditions.instructions && <p>{conditions.instructions}</p>}
      {game.note && <p>{game.note}</p>}
      <div className="game-detail-links">
        {route && <a className="game-link" href={route} target="_blank" rel="noreferrer">Маршрут</a>}
        {organizer && <a className="game-link" href={organizer} target="_blank" rel="noreferrer">Страница организатора</a>}
      </div>
      {lineup && (
        <div className="game-lineup">
          <h4>Состав · {game.roster.mainCount}/{game.roster.capacity}</h4>
          {lineup.main.length ? (
            <ul>{lineup.main.map(person => <li key={person.registrationId}>{person.displayName}</li>)}</ul>
          ) : <p>В составе пока никого нет</p>}
          {lineup.waitlist.length > 0 && (
            <>
              <h4>Резерв · {game.roster.waitingCount}</h4>
              <ol>{lineup.waitlist.map(person => <li key={person.registrationId}>{person.displayName}</li>)}</ol>
            </>
          )}
        </div>
      )}
    </div>
  );
}
