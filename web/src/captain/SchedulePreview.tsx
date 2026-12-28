import type { Schema } from '../api/client';
import { domain, priceText } from './form';
import { when } from './time';

type Game = Schema['Game'];

export function overlaps(game: Game, games: Game[]) {
  const start = (g: Game) => Date.parse(g.conditions.startsAt);
  const end = (g: Game) => g.conditions.endsAt ? Date.parse(g.conditions.endsAt) : start(g) + 10800000;
  return games.some(g => g.gameId !== game.gameId && start(g) < end(game) && start(game) < end(g));
}

export function gameCount(n: number) {
  const word = new Intl.PluralRules('ru').select(n);
  return n + (word === 'one' ? ' игру' : word === 'few' ? ' игры' : ' игр');
}

export function GameSummary({ game, games }: { game: Game; games: Game[] }) {
  const { conditions: c, roster, captain, timeZone } = game;
  const host = c.organizerUrl && domain(c.organizerUrl);
  return <>
    <small>{when(c.startsAt, timeZone)}{c.endsAt && ' — ' + when(c.endsAt, timeZone)}</small>
    <h3>{c.title}{c.number && ' №' + c.number}</h3>
    <p>{c.format === 'ONLINE' ? 'Онлайн · ' + c.instructions : [c.venue, c.address].filter(Boolean).join(' · ')}</p>
    <p>{priceText(c.price)}</p>
    {c.price.sourceText && <details><summary>Исходный текст о цене</summary>{c.price.sourceText}</details>}
    {host && <a target="_blank" rel="noreferrer" href={c.organizerUrl!}>{host}</a>}
    <p>Капитан · {captain?.displayName ?? 'Не назначен'}</p>
    <p>Состав {roster.mainCount}/{roster.capacity} · минимум {game.minToBook} · резерв {game.waitlistEnabled ? roster.waitingCount : 'выключен'}</p>
    {game.note && <p>{game.note}</p>}
    {overlaps(game, games) && <strong className="warning">Пересечение по времени</strong>}
  </>;
}

export function SchedulePreview({ preview, drafts, publish }: {
  preview: Schema['Preview'];
  drafts: Schema['DraftVersion'][];
  publish: () => void;
}) {
  const size = Array.from(preview.pinText).length;
  const overflow = size > 4096;
  return <>
    <section className="cap-panel">
      <h2>Будущий закреп</h2>
      <small>{preview.compact ? 'Компактный' : 'Полный'} · {size} из 4096 символов</small>
      {preview.warnings.map((message, i) => <p key={i} className="warning">{message}</p>)}
      {overflow && <p role="alert">Закреп не помещается. Уменьшите число новых игр. Текущий закреп сохранён.</p>}
      <p className="cap-pin">{preview.pinText}</p>
    </section>
    {preview.games.map(game => <article className="cap-panel cap-game" key={game.gameId}>
      <strong>{drafts.some(d => d.gameId === game.gameId) ? 'К публикации' : 'Уже в расписании'}</strong>
      <GameSummary game={game} games={preview.games} />
    </article>)}
    <button className="cap-primary" disabled={overflow} onClick={publish}>
      Опубликовать {gameCount(drafts.length)} в «{preview.teamName}»
    </button>
  </>;
}

const pinStatus = {
  PENDING: 'Сохранено, обновляем закреп',
  DELIVERED: 'Закреп в чате',
  FAILED: 'Сохранено. Не удалось обновить закреп',
  UNKNOWN: 'Доставка не подтверждена. Проверьте закреп в чате перед повтором.',
};

export function Delivery({ pin, refresh, repair }: {
  pin: Schema['Pin'];
  refresh: () => void;
  repair: () => void;
}) {
  return <section className="cap-panel cap-delivery">
    <strong role="status">{pinStatus[pin.status]}</strong>
    {!pin.canPin && <p>Боту нужны права на закрепление сообщений.</p>}
    {pin.status !== 'DELIVERED' && <button className="action" onClick={refresh}>Проверить доставку</button>}
    {pin.canPin && (pin.status === 'FAILED' || pin.status === 'UNKNOWN') &&
      <button className="action" onClick={repair}>
        {pin.status === 'UNKNOWN' ? 'Проверил, закрепа нет. Повторить доставку' : 'Повторить доставку'}
      </button>}
  </section>;
}
