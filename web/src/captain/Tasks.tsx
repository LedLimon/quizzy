import { useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { Icon } from '../shared/Icon';
import { DeliveryTasks } from './DeliveryTasks';
import { SourceChanges } from './SourceChanges';
import { localTime, when } from './time';

type Props = {
  compact?: boolean;
  api: Client;
  team: Schema['Membership'];
  games: Schema['Game'][];
  open: (gameId: string) => void;
  openMessages?: (id?: string) => void;
  refreshGames: (refresh: 'games' | 'schedule') => void;
  onPendingChange?: (pending: boolean) => void;
  accessError: (error: unknown) => boolean;
};

export function Tasks({ api, team, games, open, openMessages, refreshGames, onPendingChange, accessError, compact }: Props) {
  const [all, setAll] = useState(false);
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
    if (openMessages && task.kind === 'PIN_REPAIR') return [];
    const game = games.find(g => g.teamId === teamId && g.gameId === task.gameId);
    if (!canManageTeam && (!game || task.assigneeId !== memberId)) return [];
    if (game && (!game.actions.canManage || game.status !== 'PUBLISHED' || Date.parse(game.conditions.startsAt) <= Date.now())) return [];
    return [{ task, game }];
  });
  if (!canManageTeam && !failed && !entries?.length && !notice && !problem) return null;

  return <section className="cap-tasks" aria-label="Задачи капитана">
    {canManageTeam && openMessages && <DeliveryTasks api={api} teamId={teamId} games={games}
      permissionsTask={!!tasks?.some(task => task.kind === 'PIN_REPAIR')} open={openMessages} accessError={accessError} />}
    {!compact && <h2>Требует внимания{entries?.length ? ' · ' + entries.length : ''}</h2>}
    {notice && <p className="cap-notice" role="status">{notice}</p>}
    {problem && <p className="cap-error" role="alert">{problem}</p>}
    {retry && <button className="action" onClick={retry}>Повторить решение</button>}
    {failed ? <button className="action" onClick={() => setAttempt(n => n + 1)}>Не удалось загрузить задачи. Повторить</button>
      : !entries ? !compact && <small>Загружаем задачи…</small>
      : !entries.length ? !compact && <small>Открытых задач нет</small>
      : entries.slice(0, compact && !all ? 1 : entries.length).map(({ task, game }) => {
        const dueToday = compact && task.kind === 'BOOK_NOW' && task.dueAt && Date.parse(task.dueAt) > Date.now() &&
          localTime(task.dueAt, team.timeZone).slice(0, 10) === localTime(Date.now(), team.timeZone).slice(0, 10);
        const content = <>
          <small className={task.urgent ? 'cap-urgent' : ''}>
            {task.urgent && 'Срочно · '}{game?.conditions.title ?? team.teamName}
            {game && ' · ' + game.roster.mainCount + ' из ' + game.roster.capacity}
          </small>
          {dueToday && task.dueAt
            ? <strong>Минимум для брони набран · заявка до {localTime(task.dueAt, team.timeZone).slice(11)} сегодня</strong>
            : <><strong>{task.message}</strong>
              {task.dueAt && <small>Срок · {when(task.dueAt, team.timeZone)} · {team.timeZone}</small>}
            </>}
        </>;
        const id = task.gameId;
        if (task.sourceChange || ['SOURCE_CHANGED', 'SOURCE_MISSING', 'SOURCE_CANCELLED'].includes(task.kind)) {
          const actions = <>
            <SourceChanges task={task} disabled={pending || !!retry} resolve={decision => resolve(task, decision)} />
            {id && <button className="action" onClick={() => open(id)}>Открыть игру</button>}
          </>;
          return compact ? <details className="schedule-source" key={task.taskId} open={problem ? true : undefined}>
            <summary>{content}</summary>
            <div className="cap-stack">{actions}</div>
          </details> : <div className="cap-task cap-source" key={task.taskId}>{content}{actions}</div>;
        }
        return id ? <button className="cap-task" key={task.taskId} onClick={() => open(id)}>
          {compact && <Icon name="bell" />}{content}
        </button>
          : <div className="cap-task" key={task.taskId}>{content}</div>;
      })}
    {compact && !failed && entries && entries.length > 1 && <button aria-expanded={all} onClick={() => setAll(!all)}>
      {all ? 'Свернуть задачи' : 'Ещё задачи · ' + (entries.length - 1)}
    </button>}
  </section>;
}
