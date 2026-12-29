import { useState } from 'react';
import type { Schema } from '../api/client';

export const roles = { ADMIN: 'Администратор', CAPTAIN: 'Капитан', PLAYER: 'Игрок' };

const memberHint = 'Если кого-то нет, попросите его открыть ссылку команды или нажать «Мои игры» в чате. Тем, кто уже в списке, ничего делать не нужно.';

// Telegram bots are filtered at import. Also reject an explicitly flagged record.
function isPerson(member: Schema['Member']) {
  return !('isBot' in member && member.isBot);
}

// Keep focus on the administrator's current control across background reads.
function focusOnce(element: HTMLElement | null) {
  element?.focus();
}

export function CaptainPicker({ members, refresh, save }: {
  members: Schema['Member'][];
  refresh: () => void;
  save: (body: Schema['CaptainChanges']) => void;
}) {
  const people = members.filter(isPerson).flatMap(({ memberId, displayName, role, version }) =>
    version && (role === 'PLAYER' || role === 'CAPTAIN')
      ? [{ memberId, displayName, current: role === 'CAPTAIN', version }] : []);
  type Candidate = typeof people[number];
  // Store only explicit edits. A fresh snapshot supplies the defaults for everyone else.
  const [edits, setEdits] = useState(new Map<string, Candidate>());
  const [step, setStep] = useState<'choose' | 'review' | 'stale'>('choose');
  const changed = people.filter(p => {
    const edit = edits.get(p.memberId);
    return edit && edit.version === p.version && edit.current === p.current && edit.displayName === p.displayName;
  });
  if (changed.length !== edits.size) {
    setEdits(new Map(changed.map(p => [p.memberId, p])));
    setStep('stale');
  }
  const checked = (p: Candidate) => p.current !== edits.has(p.memberId);
  const count = people.filter(checked).length;

  function toggle(person: Candidate) {
    const next = new Map(edits);
    if (!next.delete(person.memberId)) next.set(person.memberId, person);
    setEdits(next);
  }

  function selectAll(selected: boolean) {
    setEdits(new Map(people.filter(p => p.current !== selected).map(p => [p.memberId, p])));
  }

  if (step === 'review') {
    const added = changed.filter(p => !p.current).map(p => p.displayName);
    const removed = changed.filter(p => p.current).map(p => p.displayName);
    return <>
      <h2 tabIndex={-1} ref={focusOnce}>Проверьте изменения</h2>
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
      <button onClick={() => setStep('choose')}>Вернуться к выбору</button>
    </>;
  }

  return <>
    <p>Капитаны могут создавать и публиковать игры, вести все игры команды и менять её настройки.</p>
    <small>Только администраторы меняют роли. Новые участники останутся игроками.</small>
    {step === 'stale' && <p role="alert" tabIndex={-1} ref={focusOnce}>
      Состав или роли изменились. Проверьте выбор ещё раз.
    </p>}
    {people.length > 0 ? <>
      <strong>Выбрано {count} из {people.length}</strong>
      <div className="cap-pair">
        <button className="action" disabled={count === people.length} onClick={() => selectAll(true)}>Выбрать всех</button>
        <button className="action" disabled={!count} onClick={() => selectAll(false)}>Снять все</button>
      </div>
      <section className="cap-panel captain-list">
        {people.map(p => <label className="cap-check" key={p.memberId}>
          <input type="checkbox" checked={checked(p)} onChange={() => toggle(p)} />
          {p.displayName}{p.current && <small aria-hidden="true">Сейчас капитан</small>}
        </label>)}
      </section>
      <button className={changed.length ? 'cap-primary cap-preview' : 'cap-primary'}
        disabled={!changed.length} onClick={() => setStep('review')}>
        Проверить изменения{changed.length > 0 && ' · ' + changed.length}
      </button>
    </> : <strong>Пока нет участников для назначения</strong>}
    <small>{memberHint}</small>
    <button className="action" onClick={refresh}>Обновить список</button>
  </>;
}

export function TeamRoles({ members, team, save }: {
  members: Schema['Member'][];
  team: Schema['Membership'];
  save: (id: string, change: Schema['RoleChange']) => void;
}) {
  const people = members.filter(isPerson);
  const admins = people.filter(m => m.role === 'ADMIN').length;
  return <>
    <p>{memberHint}</p>
    <small>Для личных уведомлений нужно нажать Start в диалоге с ботом.</small>
    {!admins && <p className="cap-warning">Администратор Telegram может вернуть управление через /setup в чате. Сначала нажмите «Старт» в личке с ботом.</p>}
    {!team.canChangeRoles && <small>Только администратор команды может менять роли.</small>}
    {people.map(member => {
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
