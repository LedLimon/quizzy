import { useState } from 'react';
import type { Schema } from '../api/client';

export const roles = { ADMIN: 'Администратор', CAPTAIN: 'Капитан', PLAYER: 'Игрок' };

export function TeamRoles({ members, team, save }: {
  members: Schema['Member'][];
  team: Schema['Membership'];
  save: (id: string, change: Schema['RoleChange']) => void;
}) {
  const admins = members.filter(m => m.role === 'ADMIN').length;
  return <>
    <p>Если участника нет в списке, попросите его открыть сообщение с играми команды и нажать «Мои игры».</p>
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
