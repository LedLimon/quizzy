import type { Schema } from '../api/client';

const fieldNames: Record<string, string> = {
  title: 'Название', organizer: 'Организатор', series: 'Серия', league: 'Лига', number: 'Номер',
  season: 'Сезон', startsAt: 'Начало', endsAt: 'Окончание', format: 'Формат', venue: 'Площадка',
  address: 'Адрес', instructions: 'Подключение', price: 'Цена', organizerLimit: 'Лимит организатора',
  organizerUrl: 'Ссылка', capacity: 'Лимит команды', minToBook: 'Минимум для брони',
};

export function SourceChanges({ task, resolve, disabled }: {
  task: Schema['Task'];
  resolve: (decision: Schema['Decision']) => void;
  disabled: boolean;
}) {
  const changes = task.sourceChange?.changes ?? [];
  return <>
    {task.kind === 'SOURCE_MISSING' && <p>Карточка пропала из афиши. Проверьте условия у организатора. Игра и записи сохранены.</p>}
    {task.kind === 'SOURCE_CANCELLED' && <p>Организатор указал отмену в афише. Проверьте её перед отменой в расписании команды.</p>}
    {changes.length > 0 && <dl className="cap-source-diff">
      {changes.map(change => <div key={change.field}>
        <dt>{fieldNames[change.field] ?? change.field}</dt>
        <dd>Было · {change.before ?? 'Нет значения'}
          {change.overridden && <small> · Ручное значение сохраняется</small>}
        </dd>
        <dd>Стало · {change.after ?? 'Нет значения'}</dd>
      </div>)}
    </dl>}
    {task.decisions.includes('ACCEPT_SOURCE') &&
      <button className="action" disabled={disabled} onClick={() => resolve('ACCEPT_SOURCE')}>Принять изменение</button>}
    {task.decisions.includes('REJECT_SOURCE') &&
      <button className="action" disabled={disabled} onClick={() => resolve('REJECT_SOURCE')}>Отклонить изменение</button>}
  </>;
}
