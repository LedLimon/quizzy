import { useState } from 'react';
import type { Schema } from '../api/client';

export const roles = { ADMIN: 'Администратор', CAPTAIN: 'Капитан', PLAYER: 'Игрок' };

const memberHint = 'Если кого-то не хватает, попросите его открыть Quizzy по ссылке команды после /setup или через «Мои игры» в чате.';

export function CaptainPicker({ members, refresh, save }: {
  members: Schema['Member'][];
  refresh: () => void;
  save: (body: Schema['CaptainChanges']) => void;
}) {
  const people = members.flatMap(({ memberId, displayName, role, version }) =>
    version && (role === 'PLAYER' || role === 'CAPTAIN')
      ? [{ memberId, displayName, current: role === 'CAPTAIN', version }] : []);
  const [selected, setSelected] = useState(() => new Set(people.filter(p => p.current).map(p => p.memberId)));
  const [review, setReview] = useState(false);
  const changed = people.filter(p => selected.has(p.memberId) !== p.current);

  function toggle(id: string) {
    const next = new Set(selected);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    setSelected(next);
  }

  if (review) {
    const added = changed.filter(p => !p.current).map(p => p.displayName);
    const removed = changed.filter(p => p.current).map(p => p.displayName);
    return <>
      <h2 tabIndex={-1} ref={el => el?.focus()}>Проверьте изменения</h2>
      {added.length > 0 && <section className="cap-panel">
        <strong>Станут капитанами · {added.length}</strong><p>{added.join(', ')}</p>
      </section>}
      {removed.length > 0 && <section className="cap-panel">
        <strong>Станут игроками · {removed.length}</strong><p>{removed.join(', ')}</p>
      </section>}
      <small>Ответственные за отдельные игры останутся прежними.</small>
      <button className="cap-primary" onClick={() => save({ changes: changed.map(p => ({
        memberId: p.memberId, expectedVersion: p.version, role: p.current ? 'PLAYER' : 'CAPTAIN',
      })) })}>Подтвердить</button>
      <button onClick={() => setReview(false)}>Вернуться к выбору</button>
    </>;
  }

  return <>
    <p>Капитаны могут создавать и публиковать игры, вести все игры команды и менять её настройки.</p>
    <small>Администраторы уже имеют эти права. Только они меняют роли. Новые участники останутся игроками.</small>
    {people.length > 0 ? <>
      <strong>Выбрано {selected.size} из {people.length}</strong>
      <div className="cap-pair">
        <button className="action" disabled={selected.size === people.length}
          onClick={() => setSelected(new Set(people.map(p => p.memberId)))}>Выбрать всех</button>
        <button className="action" disabled={!selected.size} onClick={() => setSelected(new Set())}>Снять все</button>
      </div>
      <section className="cap-panel captain-list">
        {people.map(p => <label className="cap-check" key={p.memberId}>
          <input type="checkbox" checked={selected.has(p.memberId)} onChange={() => toggle(p.memberId)} />
          {p.displayName}{p.current && <small aria-hidden="true">Сейчас капитан</small>}
        </label>)}
      </section>
      <button className={changed.length ? 'cap-primary cap-preview' : 'cap-primary'}
        disabled={!changed.length} onClick={() => setReview(true)}>
        Проверить изменения{changed.length > 0 && ' · ' + changed.length}
      </button>
    </> : <strong>Пока нет участников для назначения</strong>}
    <small>{memberHint}</small>
    {!changed.length && <button className="action" onClick={refresh}>Обновить список</button>}
  </>;
}

export function TeamRoles({ members, team, save }: {
  members: Schema['Member'][];
  team: Schema['Membership'];
  save: (id: string, change: Schema['RoleChange']) => void;
}) {
  const admins = members.filter(m => m.role === 'ADMIN').length;
  return <>
    <p>{memberHint}</p>
    <small>Для личных уведомлений нужно нажать Start в диалоге с ботом.</small>
    {!admins && <p className="cap-warning">Администратор Telegram может вернуть управление через /setup в чате.</p>}
    {!team.canChangeRoles && <small>Только администратор команды может менять роли.</small>}
    {members.map(member => {
      const { memberId, role, version, displayName } = member;
      const last = role === 'ADMIN' && admins === 1;
      return <section className="cap-panel" key={memberId}>
        <strong>{displayName}{memberId === team.memberId && ' · Вы'}</strong>
        {team.canChangeRoles && version && role ?
          <RoleEditor key={version + ':' + last} name={displayName} role={role} last={last}
            save={next => save(memberId, { role: next, expectedVersion: version })} />
          : <p>{role ? roles[role] : 'Роль недоступна'}</p>}
      </section>;
    })}
  </>;
}

function RoleEditor({ name, role, last, save }: {
  name: string; role: Schema['Role']; last: boolean; save: (role: Schema['Role']) => void;
}) {
  const [next, setNext] = useState(role);
  return <>
    <select aria-label={'Роль · ' + name} disabled={last} value={next}
      onChange={event => setNext(event.target.value as Schema['Role'])}>
      {Object.entries(roles).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </select>
    {last && <small>Это последний администратор. Сначала назначьте другого.</small>}
    {!last && next !== role && <button className="action" onClick={() => save(next)}>
      Изменить роль · {name}
    </button>}
  </>;
}
