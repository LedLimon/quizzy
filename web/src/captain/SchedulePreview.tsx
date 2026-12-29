import type { Schema } from '../api/client';
import { GameArt } from '../shared/GameArt';
import { domain, priceText } from './form';
import { editionTitle } from './series';
import { when } from './time';

type Game = Schema['Game'];
export type SelectedPreview = Schema['Preview'] & { pinSize: NonNullable<Schema['Preview']['pinSize']> };

// Use the very same JPEG files as the bot, including the captain's choice of art.
const covers = import.meta.glob<string>('../../../backend/internal/telegram/covers/*.jpg', {
  eager: true, import: 'default', query: '?url',
});

function ActionRow({ labels }: { labels?: string[] }) {
  if (!labels?.length) return null;
  return <div className="post-actions">
    {labels.map(label => <span key={label}>{label}</span>)}
  </div>;
}

function PostPreview({ preview }: { preview: SelectedPreview }) {
  const cards = preview.pinCards;
  if (!cards?.length) return <p className="cap-message">{preview.pinText}</p>;
  const rich = preview.pinSize.format === 'rich';
  return <div className="post-preview" role="group" aria-label="Предпросмотр сообщения в Telegram">
    {cards.map(({ cover, lines, buttons }, index) => {
      const src = cover && covers[`../../../backend/internal/telegram/covers/${cover}.jpg`];
      return <div className="post-game" key={index}>
        {src && <img src={src} width="960" height="240" alt={preview.games[index].conditions.organizer ?? ''} />}
        <div className="post-copy">
          {lines.map(({ bold, text }, i) => <p key={i}>{bold && <strong>{bold}</strong>}{text}</p>)}
        </div>
        {rich && <ActionRow labels={buttons} />}
      </div>;
    })}
    {!rich && cards.map((card, i) => <ActionRow key={i} labels={card.buttons} />)}
    <div className="post-app">Мои игры ↗</div>
  </div>;
}

export function overlaps(game: Game, games: Game[]) {
  const start = (g: Game) => Date.parse(g.conditions.startsAt);
  const end = (g: Game) => g.conditions.endsAt ? Date.parse(g.conditions.endsAt) : start(g) + 10800000;
  return games.some(g => g.gameId !== game.gameId && start(g) < end(game) && start(game) < end(g));
}

export function gameCount(n: number) {
  const word = new Intl.PluralRules('ru').select(n);
  return n + (word === 'one' ? ' игру' : word === 'few' ? ' игры' : ' игр');
}

export function missingConditions({ title, startsAt, format, venue, address, instructions }: Schema['Conditions']) {
  return [
    !title.trim() && 'название',
    !Number.isFinite(Date.parse(startsAt)) && 'время начала',
    format === 'UNKNOWN' && 'формат',
    format === 'OFFLINE' && !venue?.trim() && 'площадка',
    format === 'OFFLINE' && !address?.trim() && 'адрес',
    format === 'ONLINE' && !instructions?.trim() && 'инструкции для подключения',
  ].filter(Boolean);
}

export function MissingConditions({ conditions }: { conditions: Schema['Conditions'] }) {
  const fields = missingConditions(conditions);
  return fields.length > 0 && <p className="warning">Заполните поля · {fields.join(', ')}</p>;
}

export function GameConditions({ game, heading }: { game: Game; heading?: boolean }) {
  const { conditions: c, timeZone } = game;
  const host = c.organizerUrl && domain(c.organizerUrl);
  return <>
    <small>{when(c.startsAt, timeZone)}{c.endsAt && ' — ' + when(c.endsAt, timeZone)} · {timeZone}</small>
    {heading && <div className="game-heading">
      <GameArt conditions={c} city={game.city} />
      <h3>{editionTitle(c.title, c.number)}</h3>
    </div>}
    <p>{c.format === 'ONLINE' ? 'Онлайн · ' + c.instructions : [c.venue, c.address].filter(Boolean).join(' · ')}</p>
    <p>{priceText(c.price)}</p>
    {c.price.sourceText && <details><summary>Исходный текст о цене</summary>{c.price.sourceText}</details>}
    {host && <a target="_blank" rel="noreferrer" href={c.organizerUrl!}>{host}</a>}
    {game.note && <p>{game.note}</p>}
  </>;
}

export function GameSummary({ game, games }: { game: Game; games: Game[] }) {
  const { conditions: c, roster, captain } = game;
  return <>
    <GameConditions game={game} heading />
    <p>Капитан · {captain?.displayName ?? 'Не назначен'}</p>
    <p>Состав {roster.mainCount}/{roster.capacity} · минимум {game.minToBook} · резерв {game.waitlistEnabled ? roster.waitingCount : 'выключен'}</p>
    {game.status === 'DRAFT' && <MissingConditions conditions={c} />}
    {overlaps(game, games) && <strong className="warning">Пересечение по времени</strong>}
  </>;
}

export function SchedulePreview({ preview, published, publish }: {
  preview: SelectedPreview;
  published: Game[];
  publish: () => void;
}) {
  const size = preview.pinSize;
  const comparisons = [...preview.games, ...published];
  return <>
    <section className="cap-panel">
      <h2>Новое сообщение · {preview.teamName}</h2>
      <small>{preview.compact ? 'Компактный' : 'Полный'} · {size.format === 'rich' ? 'Rich' : 'Текст'}
        {' · '}{size.used} из {size.limit}</small>
      {preview.warnings.map((message, i) => <p key={i} className="warning">{message}</p>)}
      <PostPreview preview={preview} />
    </section>
    {preview.games.map(game => <article className="cap-panel cap-game" key={game.gameId}>
      <strong>К публикации</strong>
      <GameSummary game={game} games={comparisons} />
      <p>Доступно мест · {Math.max(0, game.roster.capacity - game.roster.mainCount)}</p>
      {game.bookingStatus === 'CONFIRMED' && <p>Бронь подтверждена · {game.confirmedSeats === null
        ? 'без фиксированного числа мест' : 'мест ' + game.confirmedSeats}</p>}
      {game.bookingStatus === 'NOT_REQUESTED' && <p>Заявка не подана</p>}
    </article>)}
    <button className="cap-primary" onClick={publish}>
      Опубликовать {gameCount(preview.games.length)} в «{preview.teamName}»
    </button>
  </>;
}
