import { useEffect, useState } from 'react';
import type { Client, Schema } from '../api/client';
import { when } from './time';

type Props = {
  api: Client;
  team: Schema['Membership'];
  games: Schema['Game'][];
  open: (gameId: string) => void;
  accessError: (error: unknown) => boolean;
};

export function Tasks({ api, team, games, open, accessError }: Props) {
  const [tasks, setTasks] = useState<Schema['Task'][]>();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const { teamId, canManageTeam, memberId } = team;

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setFailed(false);
    api.get('/teams/{teamId}/tasks', { path: { teamId } }, signal).then(result => {
      if (!signal.aborted) setTasks(result.items
        .filter(t => t.teamId === teamId && t.status === 'OPEN')
        .sort((a, b) => Number(b.urgent) - Number(a.urgent) ||
          (a.dueAt ? Date.parse(a.dueAt) : Infinity) - (b.dueAt ? Date.parse(b.dueAt) : Infinity)));
    }, error => {
      if (!signal.aborted && !accessError(error)) setFailed(true);
    });
    return () => controller.abort();
  }, [api, teamId, attempt, accessError, games]);

  const entries = tasks?.flatMap(task => {
    const game = games.find(g => g.teamId === teamId && g.gameId === task.gameId);
    if (!canManageTeam && (!game || task.assigneeId !== memberId)) return [];
    if (game && (!game.actions.canManage || game.status !== 'PUBLISHED' || Date.parse(game.conditions.startsAt) <= Date.now())) return [];
    return [{ task, game }];
  });
  if (!canManageTeam && !failed && !entries?.length) return null;

  return <section className="cap-tasks" aria-label="Задачи капитана">
    <h2>Требует внимания{entries?.length ? ' · ' + entries.length : ''}</h2>
    {failed ? <button className="action" onClick={() => setAttempt(n => n + 1)}>Не удалось загрузить задачи. Повторить</button>
      : !entries ? <small>Загружаем задачи…</small>
      : !entries.length ? <small>Открытых задач нет</small>
      : entries.map(({ task, game }) => {
        const content = <>
          <small className={task.urgent ? 'cap-urgent' : ''}>
            {task.urgent && 'Срочно · '}{game?.conditions.title ?? team.teamName}
            {game && ' · ' + game.roster.mainCount + ' из ' + game.roster.capacity}
          </small>
          <strong>{task.message}</strong>
          {task.dueAt && <small>Срок · {when(task.dueAt, team.timeZone)} · {team.timeZone}</small>}
        </>;
        const id = task.gameId;
        return id ? <button className="cap-task" key={task.taskId} onClick={() => open(id)}>{content}</button>
          : <div className="cap-task" key={task.taskId}>{content}</div>;
      })}
  </section>;
}
