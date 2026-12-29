import { fireEvent, render, screen } from '@testing-library/react';
import { expect, test, vi } from 'vitest';
import type { Schema } from '../api/client';
import { CaptainPicker } from './TeamRoles';

const player: Schema['Member'] = { memberId: '1', displayName: 'Юля', role: 'PLAYER', version: 2 };
const captain: Schema['Member'] = { memberId: '2', displayName: 'Олег', role: 'CAPTAIN', version: 5 };
const checkbox = (name: string) => screen.getByRole('checkbox', { name });
const click = (name: RegExp) => fireEvent.click(screen.getByRole('button', { name }));

test('выбор относится только к видимым игрокам, новые капитаны сохраняют свою роль', () => {
  const save = vi.fn();
  const bot = { ...player, memberId: '3', displayName: 'Бот', isBot: true };
  const people: Schema['Member'][] = [
    player, captain, bot, { ...player, memberId: '4', role: 'ADMIN' },
    { memberId: '5', displayName: 'Без роли' },
  ];
  const picker = (members: Schema['Member'][]) => <CaptainPicker members={members} refresh={vi.fn()} save={save} />;
  const { rerender } = render(picker(people));
  expect(screen.getAllByRole('checkbox')).toHaveLength(2);
  click(/Выбрать всех/);
  fireEvent.click(checkbox('Олег'));
  click(/Проверить изменения/);
  const confirm = screen.getByRole('button', { name: 'Подтвердить' });
  confirm.focus();
  rerender(picker([{ ...player, memberId: '6', displayName: 'Катя' }, ...people,
    { ...captain, memberId: '7', displayName: 'Вова' }]));
  expect(confirm).toHaveFocus();
  expect(save).not.toHaveBeenCalled();
  click(/Вернуться к выбору/);
  expect(checkbox('Катя')).not.toBeChecked();
  expect(checkbox('Вова')).toBeChecked();
  expect(checkbox('Олег')).not.toBeChecked();
  expect(checkbox('Юля')).toBeChecked();
  click(/Проверить изменения/);
  click(/Подтвердить/);
  expect(save).toHaveBeenCalledWith({ changes: [
    { memberId: '1', expectedVersion: 2, role: 'CAPTAIN' },
    { memberId: '2', expectedVersion: 5, role: 'PLAYER' },
  ] });
});

for (const [reason, updated] of [
  ['выхода', []],
  ['повторного вступления', [{ ...player, version: 4 }]],
  ['смены прав', [{ ...player, role: 'ADMIN', version: 3 }]],
] as const) {
  test('после ' + reason + ' нельзя подтвердить старый выбор', () => {
    const save = vi.fn();
    const picker = (members: Schema['Member'][]) => <CaptainPicker members={members} refresh={vi.fn()} save={save} />;
    const { rerender } = render(picker([player, captain]));
    fireEvent.click(checkbox('Юля'));
    fireEvent.click(checkbox('Олег'));
    click(/Проверить изменения/);
    rerender(picker([...updated, captain]));
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).toBeNull();
    expect(screen.getByRole('alert')).toHaveTextContent(/Проверьте/);
    rerender(picker([player, captain]));
    expect(checkbox('Юля')).not.toBeChecked();
    expect(checkbox('Олег')).not.toBeChecked();
    click(/Проверить изменения/);
    click(/Подтвердить/);
    expect(save).toHaveBeenCalledWith({ changes: [{ memberId: '2', expectedVersion: 5, role: 'PLAYER' }] });
  });
}
