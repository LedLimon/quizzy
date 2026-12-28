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
  if (game.myRegistration?.status === 'MAIN') return { label: 'В составе', icon: 'check' } as const;
  if (game.myRegistration?.status === 'WAITLIST') return { label: 'В резерве', icon: 'clock' } as const;
  if (!game.actions.canJoin) return { label: 'Запись закрыта', icon: 'alert' } as const;
  if (game.roster.mainCount >= game.roster.capacity) return { label: 'Есть резерв', icon: 'clock' } as const;
  return { label: 'Есть места', icon: 'check' } as const;
}

function priceText({ sourceText, unit, amountKopecks }: Schema['Price']) {
  if (sourceText) return sourceText;
  if (unit === 'FREE') return 'Бесплатно';
  if (amountKopecks === null || unit === 'UNKNOWN') return 'Цена уточняется';
  return `${(amountKopecks / 100).toLocaleString('ru-RU')} ₽ ${unit === 'PER_PERSON' ? 'с человека' : 'за команду'}`;
}

export function GameCard({ game, featured, overlaps }: { game: Schema['Game']; featured: boolean; overlaps: boolean }) {
  const { conditions, timeZone } = game;
  const startsAt = new Date(conditions.startsAt);
  const date = startsAt.toLocaleDateString('ru-RU', { day: 'numeric', month: 'long', timeZone });
  const time = startsAt.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit', timeZone });
  const status = registration(game);
  const location = conditions.format === 'ONLINE' ? 'Онлайн' : [conditions.venue, conditions.address].filter(Boolean).join(' · ');

  return (
    <article className={featured ? 'ticket ticket-featured' : 'ticket'}>
      <div className="ticket-main">
        <time dateTime={conditions.startsAt}>{date} · {time}</time>
        <div className="ticket-heading">
          <div>
            <h2>{conditions.title}</h2>
            <p className="team"><Icon name="star" size={14} />{game.teamName}</p>
          </div>
          {featured && <img src={bulb} width="82" height="82" alt="" />}
        </div>
        {location && <p className="ticket-detail"><Icon name="map" />{location}</p>}
        <p className="ticket-detail"><Icon name="ticket" />{priceText(conditions.price)}</p>
        {game.actions.canManage && <p className="team">Доступно управление игрой</p>}
        {overlaps && <p className="warning"><Icon name="alert" size={16} />Пересечение по времени</p>}
      </div>
      <div className="ticket-foot">
        <p className="game-status" data-status={status.icon}><Icon name={status.icon} size={16} />{status.label}</p>
        <p className="booking-status">{booking[game.bookingStatus]}</p>
      </div>
    </article>
  );
}
