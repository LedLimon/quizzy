import { useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { SourceChanges } from './SourceChanges';
import { when } from './time';

type Props = {
  api: Client;
  team: Schema['Membership'];
  games: Schema['Game'][];
  open: (gameId: string) => void;
  refreshGames: (refresh: 'games' | 'schedule') => void;
  onPendingChange?: (pending: boolean) => void;
  accessError: (error: unknown) => boolean;
};

export function Tasks({ api, team, games, open, refreshGames, onPendingChange, accessError }: Props) {
  const [tasks, setTasks] = useState<Schema['Task'][]>();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [notice, setNotice] = useState('');
  const [problem, setProblem] = useState('');
  const [pending, setPending] = useState(false);
  const [retry, setRetry] = useState<() => void>();
  const request = useRef<AbortController | null>(null);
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

  useEffect(() => () => request.current?.abort(), []);

  function resolve(task: Schema['Task'], decision: Schema['Decision']) {
    const send = api.command('post', '/teams/{teamId}/tasks/{id}/resolve', {
      path: { teamId, id: task.taskId }, body: { expectedVersion: task.version, decision },
    });
    async function submit() {
      if (request.current) return;
      const controller = new AbortController();
      const { signal } = controller;
      request.current = controller;
      setPending(true);
      onPendingChange?.(true);
      setNotice('');
      setProblem('');
      setRetry(undefined);
      try {
        const result = await send(signal);
        signal.throwIfAborted();
        if (result.teamId !== teamId || result.taskId !== task.taskId) throw new ApiError(403);
        setTasks(items => items?.filter(item => item.taskId !== task.taskId || item.version > result.version));
        setNotice(decision === 'ACCEPT_SOURCE' ? 'Изменение принято' : 'Изменение отклонено');
        refreshGames(decision === 'ACCEPT_SOURCE' ? 'schedule' : 'games');
      } catch (error) {
        if (signal.aborted || accessError(error)) return;
        if (error instanceof ApiError && (error.status === 409 || error.status === 422)) {
          setTasks(undefined);
          setAttempt(n => n + 1);
          setProblem(error.status === 409
            ? 'Предложение источника устарело. Сравните обновлённые условия перед решением.'
            : 'Не удалось применить решение. Проверьте условия игры или отклоните изменение.');
          refreshGames('games');
        } else {
          setProblem('Не удалось подтвердить решение по источнику.');
          setRetry(() => submit);
        }
      } finally {
        request.current = null;
        if (!signal.aborted) {
          setPending(false);
          onPendingChange?.(false);
        }
      }
    }
    void submit();
  }

  const entries = tasks?.flatMap(task => {
    const game = games.find(g => g.teamId === teamId && g.gameId === task.gameId);
    if (!canManageTeam && (!game || task.assigneeId !== memberId)) return [];
    if (game && (!game.actions.canManage || game.status !== 'PUBLISHED' || Date.parse(game.conditions.startsAt) <= Date.now())) return [];
    return [{ task, game }];
  });
  if (!canManageTeam && !failed && !entries?.length && !notice && !problem) return null;

  return <section className="cap-tasks" aria-label="Задачи капитана">
    <h2>Требует внимания{entries?.length ? ' · ' + entries.length : ''}</h2>
    {notice && <p className="cap-notice" role="status">{notice}</p>}
    {problem && <p className="cap-error" role="alert">{problem}</p>}
    {retry && <button className="action" onClick={retry}>Повторить решение</button>}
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
        if (task.sourceChange || ['SOURCE_CHANGED', 'SOURCE_MISSING', 'SOURCE_CANCELLED'].includes(task.kind)) {
          return <div className="cap-task cap-source" key={task.taskId}>
            {content}
            <SourceChanges task={task} disabled={pending || !!retry} resolve={decision => resolve(task, decision)} />
            {id && <button className="action" onClick={() => open(id)}>Открыть игру</button>}
          </div>;
        }
        return id ? <button className="cap-task" key={task.taskId} onClick={() => open(id)}>{content}</button>
          : <div className="cap-task" key={task.taskId}>{content}</div>;
      })}
  </section>;
}
