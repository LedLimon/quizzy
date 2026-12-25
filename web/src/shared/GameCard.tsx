import { Icon } from './Icon';
import bulb from './quiz-bulb.svg';

const statuses = {
  joined: { label: 'В составе', icon: 'check' },
  reserve: { label: 'В резерве', icon: 'clock' },
  available: { label: 'Есть места', icon: 'check' },
} as const;

export type Game = {
  id: string;
  title: string;
  team: string;
  startsAt: string;
  location: string;
  price: string;
  status: keyof typeof statuses;
  booking: string;
};

const date = new Intl.DateTimeFormat('ru-RU', { day: 'numeric', month: 'long', timeZone: 'Europe/Moscow' });
const time = new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit', timeZone: 'Europe/Moscow' });

export function GameCard({ game, featured }: { game: Game; featured: boolean }) {
  const startsAt = new Date(game.startsAt);
  const status = statuses[game.status];

  return (
    <article className={featured ? 'ticket ticket-featured' : 'ticket'}>
      <div className="ticket-main">
        <time dateTime={game.startsAt}>{date.format(startsAt)} · {time.format(startsAt)}</time>
        <div className="ticket-heading">
          <div>
            <h2>{game.title}</h2>
            <p className="team"><Icon name="star" size={14} />{game.team}</p>
          </div>
          {featured && <img src={bulb} width="82" height="82" alt="" />}
        </div>
        <p className="ticket-detail"><Icon name="map" />{game.location}</p>
        <p className="ticket-detail"><Icon name="ticket" />{game.price}</p>
      </div>
      <div className="ticket-foot">
        <p className="game-status" data-status={game.status}><Icon name={status.icon} size={16} />{status.label}</p>
        <p className="booking-status">{game.booking}</p>
      </div>
    </article>
  );
}
