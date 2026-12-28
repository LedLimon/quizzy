import { gameKey } from '../api/games';
import type { ScheduleItem } from '../api/games';
import { StateMessage } from '../shared/StateMessage';
import { GameDays } from './GameDays';
import type { ComponentProps } from 'react';

export function MyGames({ items, renderCard, now, overlapKeys, clearOverlap, showAll }: {
  items: ScheduleItem[];
  renderCard: ComponentProps<typeof GameDays>['renderCard'];
  now: number;
  overlapKeys?: Set<string>;
  clearOverlap: () => void;
  showAll: () => void;
}) {
  const visible = overlapKeys ? items.filter(({ game }) => overlapKeys.has(gameKey(game))) : items;
  return (
    <>
      {overlapKeys && <button className="action" type="button" onClick={clearOverlap}>Показать все мои игры</button>}
      {visible.length > 0 ? <GameDays items={visible} renderCard={renderCard} now={now} /> : (
        <StateMessage kind="empty" title={overlapKeys ? 'Пересечение больше не актуально' : 'У вас пока нет записей'}
          action={overlapKeys ? undefined : { label: 'Посмотреть все игры', onClick: showAll }} />
      )}
    </>
  );
}
