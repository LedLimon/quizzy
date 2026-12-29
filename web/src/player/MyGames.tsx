import type { ScheduleItem } from '../api/games';
import { StateMessage } from '../shared/StateMessage';
import { GameDays } from './GameDays';
import type { ComponentProps } from 'react';

export function MyGames({ items, renderCard, now, showAll }: {
  items: ScheduleItem[];
  renderCard: ComponentProps<typeof GameDays>['renderCard'];
  now: number;
  showAll: () => void;
}) {
  if (items.length) return <GameDays items={items} renderCard={renderCard} now={now} />;
  return (
    <StateMessage kind="empty" title="У вас пока нет записей"
      action={{ label: 'Посмотреть все игры', onClick: showAll }} />
  );
}
