import { useEffect, useState } from 'react';
import { ApiError, type Client, type Schema } from '../api/client';
import { settingsApi } from '../api/settings';
import { editionTitle } from './series';
import { when } from './time';

type Publication = Schema['PublicationRecord'];

const statuses = {
  PENDING: 'Обновляем сообщение',
  DELIVERED: 'Сообщение в чате',
  FAILED: 'Не удалось доставить сообщение',
  UNKNOWN: 'Доставка не подтверждена',
};

export const messagesTitle = 'Сообщения в чате';

export function messageLabel(item: Publication, games: Schema['Game'][]) {
  const id = item.gameIds[0];
  const game = games.find(g => g.gameId === id);
  const title = game ? editionTitle(game.conditions.title, game.conditions.number) : 'Игра ' + id.slice(-8);
  return title + (item.gameIds.length > 1 ? ' и ещё ' + (item.gameIds.length - 1) : '');
}

type Props = {
  api: Client;
  team: Schema['Membership'];
  initialId?: string;
  accessError: (error: unknown) => boolean;
  run: (task: (signal: AbortSignal) => Promise<void>) => void;
};

export function ChatMessages({ api, team, initialId, accessError, run }: Props) {
  const { teamId, timeZone: zone } = team;
  const [items, setItems] = useState<Publication[]>();
  const [games, setGames] = useState<Schema['Game'][]>([]);
  const [selected, select] = useState(initialId);
  const [problem, setProblem] = useState('');
  const service = settingsApi(api, teamId);

  async function read(signal: AbortSignal) {
    try {
      const records = await service.publications(signal);
      if (signal.aborted) return;
      setItems(records);
      select(previous => previous ?? records[0]?.publicationId);
      setProblem('');
    } catch (error) {
      if (signal.aborted || accessError(error)) return;
      setItems(undefined);
      setProblem('Не удалось загрузить сообщения.');
    }
  }

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    void read(signal);
    // Keep recovery available even when game titles cannot be loaded.
    service.published(signal).then(items => {
      if (!signal.aborted) setGames(items);
    }, error => { if (!signal.aborted) accessError(error); });
    return () => controller.abort();
  }, [api, teamId]);

  function repair(publicationId: string, body?: Schema['PinDecision']) {
    const send = api.command('post', '/teams/{teamId}/publications/{publicationId}/repair', {
      path: { teamId, publicationId }, body,
    });
    setProblem('');
    run(async signal => {
      try {
        const updated = await send(signal);
        signal.throwIfAborted();
        if (updated.teamId !== teamId || updated.publicationId !== publicationId) throw new ApiError(403);
        setItems(old => old?.map(p => p.publicationId === publicationId ? updated : p));
      } catch (error) {
        if (!(error instanceof ApiError && [404, 409].includes(error.status))) throw error;
        // Never replay a decision for an old attempt against the new one.
        setItems(undefined);
        await read(signal);
        if (!signal.aborted) setProblem(previous => previous || 'Статус доставки изменился. Проверьте сообщение в текущем чате ещё раз.');
      }
    });
  }

  const refresh = () => run(read);
  if (!items) return problem
    ? <button className="action" onClick={refresh}>{problem} Повторить</button>
    : <p role="status">Загружаем сообщения…</p>;
  if (!items.length) return <>
    <p>Пока нет сообщений с играми.</p>
    <button className="action" onClick={refresh}>Обновить список</button>
  </>;
  const current = items.find(p => p.publicationId === selected);
  function title(id: string) {
    const game = games.find(g => g.gameId === id);
    if (!game) return 'Игра ' + id.slice(-8);
    const { startsAt, title, number } = game.conditions;
    return when(startsAt, game.timeZone) + ' · ' + editionTitle(title, number);
  }
  return <section className="cap-panel cap-delivery" aria-label={messagesTitle}>
    {problem && <p role="alert">{problem}</p>}
    <label>Подборка
      <select value={current?.publicationId ?? ''} onChange={event => select(event.target.value)}>
        {!current && <option disabled value="">Выберите подборку</option>}
        {items.map(p => <option key={p.publicationId} value={p.publicationId}>
          {p.delivery.messageId && '№' + p.delivery.messageId + ' · '}{title(p.gameIds[0])}
          {p.gameIds.length > 1 && ' и ещё ' + (p.gameIds.length - 1)} · {statuses[p.delivery.status]}
        </option>)}
      </select>
    </label>
    {current ? <>
      {current.gameIds.map(id => <p key={id}>{title(id)}</p>)}
      <Delivery item={current} zone={zone} refresh={refresh} repair={repair} />
    </> : <p role="alert">Это сообщение больше недоступно. Выберите другую подборку.</p>}
  </section>;
}

function Delivery({ item, zone, refresh, repair }: {
  item: Publication;
  zone: string;
  refresh: () => void;
  repair: (id: string, decision?: Schema['PinDecision']) => void;
}) {
  const { publicationId, delivery } = item;
  const { status, canSend, messageId, review, lastSuccessAt } = delivery;
  return <>
    <strong role="status">{statuses[status]}{messageId && ' · №' + messageId}</strong>
    {lastSuccessAt && <small>Последнее обновление · {when(lastSuccessAt, zone)} · {zone}</small>}
    {!canSend && <p className="warning">Боту нужны права на отправку сообщений в чат. Попросите администратора вернуть их и проверьте доставку.</p>}
    <button className="action" onClick={refresh}>Проверить доставку</button>
    {canSend && (status === 'FAILED' || status === 'DELIVERED') &&
      <button className="action" onClick={() => repair(publicationId)}>
        {status === 'FAILED' ? 'Повторить доставку' : 'Восстановить сообщение'}
      </button>}
    {canSend && status === 'UNKNOWN' && review &&
      <Review key={[publicationId, review.jobId, review.attempt].join(':')}
        review={review} decide={decision => repair(publicationId, decision)} />}
  </>;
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
