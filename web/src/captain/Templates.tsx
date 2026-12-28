import { useState } from 'react';
import type { Schema } from '../api/client';
import { PublicationForm } from './PublicationForm';

export function Templates({ templates, members, defaults, initialKey, save }: {
  initialKey: string;
  templates: Schema['Template'][];
  members: Schema['Member'][];
  defaults: Schema['Defaults'];
  save: (key: string, body: Schema['SaveTemplate']) => void;
}) {
  const [key, setKey] = useState(templates.some(t => t.key === initialKey) ? initialKey : '');
  const current = templates.find(t => t.key === key);
  const inactive = current?.captainId && !members.some(m => m.memberId === current.captainId);

  function submit(form: FormData, defaults: Schema['Defaults']) {
    const text = (field: string) => String(form.get(field)).trim();
    save(current?.key ?? crypto.randomUUID(), {
      expectedVersion: current?.version ?? 0, organizer: text('organizer'), series: text('series'),
      league: text('league') || null, captainId: text('captainId') || null, favorite: form.has('favorite'), defaults,
    });
  }

  return <>
    <label>Шаблон серии
      <select value={key} onChange={e => setKey(e.target.value)}>
        <option value="">＋ Новый шаблон</option>
        {templates.map(t => <option key={t.key} value={t.key}>
          {t.favorite ? '★ ' : ''}{[t.organizer, t.series, t.league].filter(Boolean).join(' · ')}
        </option>)}
      </select>
    </label>
    <small>Новый шаблон использует настройки команды. При создании игры его условия можно изменить.</small>
    <PublicationForm key={key} defaults={current?.defaults ?? defaults} submit={submit} label="Сохранить шаблон">
      <section className="cap-panel">
        <label>Организатор<input name="organizer" required pattern=".*\S.*" defaultValue={current?.organizer} /></label>
        <label>Серия<input name="series" required pattern=".*\S.*" defaultValue={current?.series} /></label>
        <label>Лига<input name="league" defaultValue={current?.league ?? ''} /></label>
        <label>Капитан игры
          <select name="captainId" defaultValue={inactive ? '' : current?.captainId ?? ''}>
            <option value="">Создатель игры</option>
            {members.map(m => <option key={m.memberId} value={m.memberId}>{m.displayName}</option>)}
          </select>
        </label>
        {inactive && <small>Прежний капитан вышел из команды. Проверьте назначение.</small>}
        <label className="cap-check"><input type="checkbox" name="favorite" defaultChecked={current?.favorite} />
          Добавить в избранное</label>
      </section>
    </PublicationForm>
  </>;
}
