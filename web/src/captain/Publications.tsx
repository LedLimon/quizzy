import { useState } from 'react';
import type { Schema } from '../api/client';
import { editionTitle } from './series';
import { when } from './time';

type Publication = Schema['PublicationRecord'];

const statuses = {
  PENDING: 'Обновляем сообщение',
  DELIVERED: 'Сообщение в чате',
  FAILED: 'Не удалось доставить сообщение',
  UNKNOWN: 'Доставка не подтверждена',
};

export function Publications({ items, selected, select, games, zone, refresh, repair }: {
  items?: Publication[];
  selected?: string;
  select: (id: string) => void;
  games: Schema['Game'][];
  zone: string;
  refresh: () => void;
  repair: (id: string, decision?: Schema['PinDecision']) => void;
}) {
  if (!items) return <button className="action" onClick={refresh}>Не удалось загрузить публикации. Повторить</button>;
  const current = items.find(p => p.publicationId === selected) ?? items[0];
  if (!current) return null;
  const { publicationId, delivery } = current;
  const { status, canSend, messageId, review, lastSuccessAt } = delivery;
  const byId = new Map(games.map(game => [game.gameId, game]));
  function title(id: string) {
    const game = byId.get(id);
    if (!game) return 'Игра ' + id.slice(-8);
    const { startsAt, title, number } = game.conditions;
    return when(startsAt, game.timeZone) + ' · ' + editionTitle(title, number);
  }
  return <section className="cap-panel cap-delivery" aria-label="Публикации">
    <h2>Публикации · {items.length}</h2>
    <label>Подборка
      <select value={publicationId} onChange={event => select(event.target.value)}>
        {items.map(p => <option key={p.publicationId} value={p.publicationId}>
          {p.delivery.messageId && '№' + p.delivery.messageId + ' · '}{title(p.gameIds[0])}
          {p.gameIds.length > 1 && ' и ещё ' + (p.gameIds.length - 1)} · {statuses[p.delivery.status]}
        </option>)}
      </select>
    </label>
    {current.gameIds.map(id => <p key={id}>{title(id)}</p>)}
    <strong role="status">{statuses[status]}{messageId && ' · №' + messageId}</strong>
    {lastSuccessAt && <small>Последнее обновление · {when(lastSuccessAt, zone)} · {zone}</small>}
    {!canSend && <p className="warning">Боту нужны права на отправку сообщений в чат.</p>}
    <button className="action" onClick={refresh}>Проверить доставку</button>
    {canSend && (status === 'FAILED' || status === 'DELIVERED') &&
      <button className="action" onClick={() => repair(publicationId)}>
        {status === 'FAILED' ? 'Повторить доставку' : 'Восстановить сообщение'}
      </button>}
    {canSend && status === 'UNKNOWN' && review &&
      <Review key={[publicationId, review.jobId, review.attempt].join(':')}
        review={review} decide={decision => repair(publicationId, decision)} />}
  </section>;
}

function Review({ review, decide }: {
  review: NonNullable<Publication['delivery']['review']>;
  decide: (decision: Schema['PinDecision']) => void;
}) {
  const [number, setNumber] = useState('');
  const messageId = Number(number);
  const valid = /^[1-9]\d*$/.test(number) && Number.isSafeInteger(messageId);
  return <>
    <p>Проверьте, есть ли сообщение бота с этой подборкой в текущем чате команды.</p>
    <label>Номер найденного сообщения
      <input inputMode="numeric" value={number} onChange={e => setNumber(e.target.value.trim())}
        aria-invalid={number !== '' && !valid} />
      <small>Последнее число в ссылке на сообщение бота.</small>
    </label>
    <button className="action" disabled={!valid} onClick={() => decide({ ...review, decision: 'FOUND', messageId })}>
      Сообщение найдено. Использовать его
    </button>
    <button className="action" disabled={number !== ''} onClick={() => decide({ ...review, decision: 'ABSENT' })}>
      Проверил, сообщения нет. Повторить доставку
    </button>
  </>;
}
