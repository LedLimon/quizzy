import type { Schema } from '../api/client';
import { GameArt } from '../shared/GameArt';
import { domain, priceText } from './form';
import { editionTitle } from './series';
import { when } from './time';

type Game = Schema['Game'];
export type SelectedPreview = Schema['Preview'] & { pinSize: NonNullable<Schema['Preview']['pinSize']> };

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

export function GameSummary({ game, games }: { game: Game; games: Game[] }) {
  const { conditions: c, roster, captain, timeZone } = game;
  const host = c.organizerUrl && domain(c.organizerUrl);
  return <>
    <small>{when(c.startsAt, timeZone)}{c.endsAt && ' — ' + when(c.endsAt, timeZone)} · {timeZone}</small>
    <div className="game-heading">
      <GameArt conditions={c} city={game.city} />
      <h3>{editionTitle(c.title, c.number)}</h3>
    </div>
    <p>{c.format === 'ONLINE' ? 'Онлайн · ' + c.instructions : [c.venue, c.address].filter(Boolean).join(' · ')}</p>
    <p>{priceText(c.price)}</p>
    {c.price.sourceText && <details><summary>Исходный текст о цене</summary>{c.price.sourceText}</details>}
    {host && <a target="_blank" rel="noreferrer" href={c.organizerUrl!}>{host}</a>}
    <p>Капитан · {captain?.displayName ?? 'Не назначен'}</p>
    <p>Состав {roster.mainCount}/{roster.capacity} · минимум {game.minToBook} · резерв {game.waitlistEnabled ? roster.waitingCount : 'выключен'}</p>
    {game.note && <p>{game.note}</p>}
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
      <p className="cap-message">{preview.pinText}</p>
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
