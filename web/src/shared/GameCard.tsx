import type { ReactNode } from 'react';
import type { Schema } from '../api/client';
import { canJoin } from '../api/games';
import { Icon } from './Icon';
import { ParticipantName } from './ParticipantName';
import { GameArt } from './GameArt';

export const booking = {
  CONFIRMED: 'Бронь подтверждена',
  DECLINED: 'Отказ в брони',
  REQUESTED: 'Заявка отправлена',
  NOT_REQUESTED: 'Брони пока нет',
};

function registration(game: Schema['Game']) {
  if (game.status === 'CANCELLED') return { label: 'Игра отменена', icon: 'alert' } as const;
  if (game.myRegistration?.status === 'MAIN') return { label: 'В составе', icon: 'check' } as const;
  if (game.myRegistration?.status === 'WAITLIST') return { label: 'В резерве', icon: 'clock' } as const;
  if (!canJoin(game)) return { label: 'Запись закрыта', icon: 'alert' } as const;
  if (game.roster.canWaitlist) return { label: 'Есть резерв', icon: 'clock' } as const;
  return { label: 'Есть места', icon: 'check' } as const;
}

function rubles(kopecks: number) {
  return (kopecks / 100).toLocaleString('ru-RU') + ' ₽';
}

function amountText(unit: Schema['Price']['unit'], amountKopecks: number | null) {
  if (unit === 'FREE') return 'Бесплатно';
  if (amountKopecks === null) return 'Цена уточняется';
  return rubles(amountKopecks) + (unit === 'PER_PERSON' ? ' с человека' : unit === 'PER_TEAM' ? ' за команду' : '');
}

export function priceText({ unit, amountKopecks, extra }: Schema['Price']) {
  const base = unit === 'UNKNOWN' ? 'Цена уточняется' : amountText(unit, amountKopecks);
  if (!extra) return base;
  const label = extra.description ?? (extra.kind === 'DEPOSIT' ? 'Депозит' : extra.kind === 'MIN_ORDER' ? 'Минимальный заказ' : 'Доплата');
  return `${base} · ${label} ${amountText(extra.unit, extra.amountKopecks)}`;
}

function estimateText({ estimate, roster }: Schema['Game']) {
  if (!estimate || !roster.mainCount) return;
  const { gamePerPersonKopecks: game, minimumPerPersonKopecks: minimum } = estimate;
  const parts = [
    game !== null && rubles(game) + ' за игру',
    minimum !== null && 'минимум ' + rubles(minimum) + ' за вечер',
  ].filter(Boolean);
  if (parts.length) return 'Ориентировочно на человека · ' + parts.join(', ');
}

export function venueAddress({ conditions, city }: Schema['Game']) {
  const address = conditions.address?.trim();
  const town = city?.trim();
  if (!address || !town) return address;
  const includesCity = address.split(',').some(part =>
    part.trim().replace(/^(?:г\.|город)\s*/i, '').toLocaleLowerCase('ru') === town.toLocaleLowerCase('ru'));
  return includesCity ? address : town + ', ' + address;
}

export function organizerLink(value: string | null) {
  if (!value || !URL.canParse(value)) return;
  const url = new URL(value);
  if (url.protocol === 'https:' && !url.username && !url.password) return url;
}

export function GameCard({ game, featured, compact, onOpen, onManage, details, manage, action }: {
  game: Schema['Game'];
  featured?: boolean;
  compact?: boolean;
  onOpen?: () => void;
  onManage?: () => void;
  details?: Schema['GameDetail'];
  manage?: ReactNode;
  action?: ReactNode;
}) {
  const { conditions, timeZone } = game;
  const startsAt = new Date(conditions.startsAt);
  const date = startsAt.toLocaleDateString('ru-RU', { day: 'numeric', month: 'long', timeZone });
  const time = startsAt.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone });
  const status = registration(game);
  const address = conditions.format === 'ONLINE' ? undefined : venueAddress(game);
  const location = conditions.format === 'ONLINE' ? 'Онлайн' : [conditions.venue, address].filter(Boolean).join(' · ');
  const route = address && 'https://yandex.ru/maps/?mode=routes&rtext=~' + encodeURIComponent(address);
  const estimate = estimateText(game);
  const position = game.status === 'PUBLISHED' && game.myRegistration?.status === 'WAITLIST' ? game.myRegistration.position : null;
  const managementNotice = !compact && game.actions.canManage && !!onOpen;
  const team = <p className="team"><Icon name="star" size={14} />{game.teamName}</p>;

  return (
    <article className={featured ? 'ticket ticket-featured' : 'ticket'}>
      <div className="ticket-main">
        {!compact && <time dateTime={conditions.startsAt}>{date} · {time} · {timeZone}</time>}
        <div className="ticket-heading">
          <div>
            <h3>{onOpen ? <button className="game-title" type="button" onClick={onOpen}>{conditions.title}</button> : conditions.title}</h3>
            {compact ? <div className="ticket-meta">
              <time dateTime={conditions.startsAt}>{time} · {timeZone === 'Europe/Moscow' ? 'МСК' : timeZone}</time>
              {team}
            </div> : team}
          </div>
          <GameArt conditions={conditions} city={game.city} />
        </div>
        {location && <p className="ticket-detail"><Icon name="map" />{location}</p>}
        <p className="ticket-detail"><Icon name="ticket" />{priceText(conditions.price)}</p>
        {estimate && <p className="ticket-detail">{estimate}</p>}
      </div>
      <div className="ticket-foot">
        <p className="game-status" data-status={status.icon}>
          <Icon name={status.icon} size={16} /><span>{status.label}</span>{position && <span>№{position}</span>}
        </p>
        <p className="booking-status">{booking[game.bookingStatus]}</p>
      </div>
      {(managementNotice || onManage) && (
        <div className="game-card-notices">
          {onManage ? <button className="game-text-action" type="button" onClick={onManage}>Управлять</button>
            : <p className="team">Доступно управление игрой</p>}
        </div>
      )}
      {details && <GameDetails details={details} route={route} />}
      {(action || manage || (!details && route && !canJoin(game) && !game.actions.canLeave)) && (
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
  const organizer = organizerLink(conditions.organizerUrl);
  return (
    <div className="game-details">
      {game.captain && <p>Капитан · {game.captain.displayName}</p>}
      {game.confirmedSeats !== null && <p>Подтверждённых мест · {game.confirmedSeats}</p>}
      {game.bookingAtRisk && <p className="warning">Бронь под угрозой</p>}
      {game.cancellationReason && <p className="warning">{game.cancellationReason}</p>}
      {conditions.instructions && <p>{conditions.instructions}</p>}
      {game.note && <p>{game.note}</p>}
      {conditions.price.sourceText && <details><summary>Исходный текст о цене</summary>{conditions.price.sourceText}</details>}
      <div className="game-detail-links">
        {route && <a className="game-link" href={route} target="_blank" rel="noreferrer">Маршрут</a>}
        {organizer && <a className="game-link" href={organizer.href} target="_blank" rel="noreferrer">
          Страница организатора · {organizer.hostname}
        </a>}
      </div>
      {lineup && (
        <div className="game-lineup">
          {game.actions.canJoin && <p>Доступно мест · {game.roster.availableSeats}</p>}
          <h4>Состав · {game.roster.mainCount}/{game.roster.capacity}</h4>
          {lineup.main.length ? (
            <ul>{lineup.main.map(person => <li key={person.registrationId}><ParticipantName {...person} /></li>)}</ul>
          ) : <p>В составе пока никого нет</p>}
          {lineup.waitlist.length > 0 && (
            <>
              <h4>Резерв · {game.roster.waitingCount}</h4>
              <ol>{lineup.waitlist.map(person => <li key={person.registrationId}><ParticipantName {...person} /></li>)}</ol>
            </>
          )}
        </div>
      )}
    </div>
  );
}
