import { useState } from 'react';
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
    <h3>{c.title}{c.number && ' №' + c.number}</h3>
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

export function SchedulePreview({ preview, drafts, publish }: {
  preview: Schema['Preview'];
  drafts: Schema['DraftVersion'][];
  publish: () => void;
}) {
  const size = preview.pinSize;
  return <>
    <section className="cap-panel">
      <h2>Будущий закреп · {preview.teamName}</h2>
      <small>{preview.compact ? 'Компактный' : 'Полный'}
        {size && ` · ${size.format === 'rich' ? 'Rich' : 'Текст'} · ${size.used} из ${size.limit}`}</small>
      {preview.warnings.map((message, i) => <p key={i} className="warning">{message}</p>)}
      <p className="cap-pin">{preview.pinText}</p>
    </section>
    {preview.games.map(game => <article className="cap-panel cap-game" key={game.gameId}>
      <strong>{drafts.some(d => d.gameId === game.gameId) ? 'К публикации' : 'Уже в расписании'}</strong>
      <GameSummary game={game} games={preview.games} />
    </article>)}
    <button className="cap-primary" onClick={publish}>
      Опубликовать {gameCount(drafts.length)} в «{preview.teamName}»
    </button>
  </>;
}

const pinStatus = {
  PENDING: 'Сохранено, обновляем закреп',
  DELIVERED: 'Закреп в чате',
  FAILED: 'Сохранено. Не удалось обновить закреп',
  UNKNOWN: 'Доставка не подтверждена. Проверьте сообщения бота в текущем чате команды, включая незакреплённые.',
};

export function Delivery({ pin, refresh, repair, zone }: {
  pin: Schema['Pin'];
  zone?: string;
  refresh: () => void;
  repair: (decision?: Schema['PinDecision']) => void;
}) {
  const [number, setNumber] = useState('');
  const messageId = Number(number);
  const valid = /^[1-9]\d*$/.test(number) && Number.isSafeInteger(messageId);
  const review = pin.review;
  return <section className="cap-panel cap-delivery">
    {zone && <h2>Закреп в Telegram</h2>}
    <strong role="status">{pinStatus[pin.status]}</strong>
    {zone && pin.canPin && <p>У бота есть права на закрепление.</p>}
    {!pin.canPin && <p>Боту нужны права на закрепление сообщений.</p>}
    {zone && <small>Последняя синхронизация<br />{pin.lastSuccessAt
      ? new Date(pin.lastSuccessAt).toLocaleString('ru-RU', {
        timeZone: zone, dateStyle: 'short', timeStyle: 'short',
      }) + ' · ' + zone : 'Ещё не было'}</small>}
    {(zone || pin.status !== 'DELIVERED') && <button className="action" onClick={refresh}>Проверить доставку</button>}
    {pin.canPin && (pin.status === 'FAILED' || (zone && pin.status === 'DELIVERED')) &&
      <button className="action" onClick={() => repair()}>{zone ? 'Восстановить закреп' : 'Повторить доставку'}</button>}
    {pin.canPin && pin.status === 'UNKNOWN' && review && <>
      <label>Номер найденного сообщения
        <input inputMode="numeric" value={number} onChange={e => setNumber(e.target.value.trim())}
          aria-invalid={number !== '' && !valid} />
        <small>Последнее число в ссылке на сообщение бота с расписанием.</small>
      </label>
      <button className="action" disabled={!valid} onClick={() => repair({ ...review, decision: 'FOUND', messageId })}>
        Сообщение найдено. Использовать его
      </button>
      <button className="action" disabled={number !== ''} onClick={() => repair({ ...review, decision: 'ABSENT' })}>
        Проверил, сообщения нет. Повторить доставку
      </button>
    </>}
  </section>;
}
