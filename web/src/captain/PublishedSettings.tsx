import { useEffect, useRef, useState } from 'react';
import type { Schema } from '../api/client';
import { gameCount } from './SchedulePreview';

type Field = keyof Schema['Defaults'];
type Game = Schema['Game'];
export type Edit = { game: Game; fields: Schema['GameFields'] };

function fullDate(instant: string, timeZone: string) {
  return new Date(instant).toLocaleString('ru-RU', {
    timeZone, day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
  });
}

export function gameLabel({ conditions, timeZone }: Game) {
  const { startsAt, title, number, format, venue, address } = conditions;
  return [fullDate(startsAt, timeZone), timeZone, title, number && '№' + number,
    format === 'ONLINE' ? 'Онлайн' : venue, address].filter(Boolean).join(' · ');
}

function changes(game: Game, keys: Field[], defaults: Schema['Defaults']): Edit {
  const fields: Schema['GameFields'] = {};
  for (const key of keys) {
    if (key === 'deadlineMinutesBeforeStart') {
      const minutes = defaults[key];
      fields.bookingDeadlineAt = minutes === null ? null :
        new Date(Date.parse(game.conditions.startsAt) - minutes * 60000).toISOString();
    } else {
      Object.assign(fields, { [key]: defaults[key] });
    }
  }
  return { game, fields };
}

export function PublishedSettings({ games, defaults, apply }: {
  games: Game[];
  defaults: Schema['Defaults'];
  apply: (edits: Edit[]) => void;
}) {
  const [keys, setKeys] = useState<Field[]>([]);
  const [selected, setSelected] = useState<Game[]>([]);
  const [review, setReview] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus();
    heading.current?.scrollIntoView({ block: 'start' });
  }, [review]);
  const { reminders, deadlineMinutesBeforeStart: minutes } = defaults;
  const times = [reminders.dayBefore && 'за день', reminders.localTime && 'в ' + reminders.localTime,
    reminders.twoHoursBefore && 'за два часа'].filter(Boolean).join(', ');
  const names: Record<Field, string> = {
    minToBook: 'Минимум для брони · ' + defaults.minToBook,
    capacity: 'Лимит мест · ' + defaults.capacity,
    waitlistEnabled: 'Резерв · ' + (defaults.waitlistEnabled ? 'включить' : 'выключить'),
    showPrice: defaults.showPrice ? 'Показывать цену' : 'Скрыть цену',
    showAddress: defaults.showAddress ? 'Показывать адрес' : 'Скрыть адрес',
    deadlineMinutesBeforeStart: minutes ? 'Срок заявки · за ' + minutes + ' мин' : 'Убрать срок заявки',
    reminders: 'Напоминания · ' + (times || 'выключить'),
  };
  if (!games.length) return <p>Нет предстоящих опубликованных игр.</p>;
  if (review) {
    const edits = selected.map(game => changes(game, keys, defaults));
    return <>
      <section className="cap-panel">
        <h2 tabIndex={-1} ref={heading}>Проверьте изменения</h2>
        {keys.map(key => <p key={key}>{names[key]}</p>)}
      </section>
      <section className="cap-panel">
        <h2>Затронутые даты</h2>
        {edits.map(({ game, fields }) => <div key={game.gameId}>
          <strong>{gameLabel(game)}</strong>
          {fields.bookingDeadlineAt && <p>Заявка до {fullDate(fields.bookingDeadlineAt, game.timeZone)}</p>}
        </div>)}
      </section>
      <small>Игры сохраняются по очереди. При ошибке предыдущие изменения останутся в силе.</small>
      <button className="cap-primary" onClick={() => apply(edits)}>Обновить {gameCount(edits.length)}</button>
      <button className="action" onClick={() => setReview(false)}>Изменить выбор</button>
    </>;
  }
  const waiting = keys.includes('waitlistEnabled') && !defaults.waitlistEnabled &&
    selected.some(game => game.roster.waitingCount > 0);
  return <>
    <section className="cap-panel settings-checks">
      <h2>Что перенести</h2>
      <small>Выберите сохранённые настройки команды. Остальные условия игр сохранятся.</small>
      {(Object.keys(names) as Field[]).map(key => <label key={key} className="cap-check">
        <input type="checkbox" checked={keys.includes(key)} onChange={e =>
          setKeys(e.target.checked ? [...keys, key] : keys.filter(k => k !== key))} />{names[key]}
      </label>)}
    </section>
    <section className="cap-panel settings-checks">
      <h2>На какие игры</h2>
      {games.map(game => <label className="cap-check" key={game.gameId}>
        <input type="checkbox" checked={selected.includes(game)} onChange={e =>
          setSelected(e.target.checked ? [...selected, game] : selected.filter(g => g !== game))} />
        {gameLabel(game)}
      </label>)}
    </section>
    {waiting && <p role="alert">В резерве есть игроки. Оставьте резерв включённым или исключите эти игры.</p>}
    <button className="cap-primary" disabled={!keys.length || !selected.length || waiting}
      onClick={() => setReview(true)}>Проверить даты</button>
  </>;
}
