import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { isArchivedGame, loadArchivePage } from '../api/archive';
import type { Client, Schema } from '../api/client';
import { gameKey, loadGame } from '../api/games';
import { ArchiveCard, archiveGameButtonId } from '../shared/ArchiveCard';
import { StateMessage } from '../shared/StateMessage';
import { localDay } from './GameDays';
import './archive.css';

type Game = Schema['Game'];
type ArchiveProps = {
  api: Client;
  profile: { me: Schema['Me']; signal: AbortSignal };
  tab: 'mine' | 'all';
  filter: string;
  accessError: (error: unknown) => boolean;
  showSchedule: () => void;
};

function months(items: Game[]) {
  const grouped = new Map<number, Game[]>();
  const sorted = [...items].sort((a, b) => Date.parse(b.conditions.startsAt) - Date.parse(a.conditions.startsAt));
  for (const game of sorted) {
    const date = new Date(localDay(game.conditions.startsAt, game.timeZone));
    const month = Date.UTC(date.getUTCFullYear(), date.getUTCMonth());
    const group = grouped.get(month);
    if (group) group.push(game);
    else grouped.set(month, [game]);
  }
  return [...grouped].sort(([a], [b]) => b - a);
}

const monthFormat = new Intl.DateTimeFormat('ru-RU', { month: 'long', year: 'numeric', timeZone: 'UTC' });

export function Archive(props: ArchiveProps) {
  const [personalTeam, setPersonalTeam] = useState('');
  const { profile, tab } = props;
  const filter = tab === 'mine' ? personalTeam : props.filter;
  return (
    <div className="game-archive">
      {tab === 'mine' && profile.me.teams.length > 1 && (
        <select className="archive-team-filter" aria-label="Команда" value={personalTeam}
          onChange={event => setPersonalTeam(event.target.value)}>
          <option value="">Все команды</option>
          {profile.me.teams.map(team => <option key={team.teamId} value={team.teamId}>{team.teamName}</option>)}
        </select>
      )}
      <ArchiveFeed key={`${tab}/${filter}`} {...props} filter={filter} />
    </div>
  );
}

function ArchiveFeed({ api, profile, tab, filter, accessError, showSchedule }: ArchiveProps) {
  const [page, setPage] = useState<Schema['GamesPage']>();
  const [request, setRequest] = useState<{ cursor?: string }>({});
  const [pending, setPending] = useState(true);
  const [failed, setFailed] = useState(false);
  const [opened, setOpened] = useState<{ game: Game; results: boolean }>();
  const returnTo = useRef<string>(null);
  const teamIds = profile.me.teams.map(team => team.teamId).join(',');

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    const available = new Set(teamIds.split(','));
    loadArchivePage(api, tab, filter, request.cursor, signal).then(
      next => {
        if (signal.aborted) return;
        setPage(current => {
          const unique = new Map(current?.items.map(game => [gameKey(game), game]));
          for (const game of next.items) {
            if (isArchivedGame(game) && available.has(game.teamId) && (!filter || game.teamId === filter)
              && !unique.has(gameKey(game))) unique.set(gameKey(game), game);
          }
          return { items: [...unique.values()], nextCursor: next.nextCursor };
        });
        setPending(false);
      },
      error => {
        if (signal.aborted || accessError(error)) return;
        setPending(false);
        setFailed(true);
      },
    );
    return () => controller.abort();
  }, [api, tab, filter, teamIds, request, accessError]);

  useLayoutEffect(() => {
    if (opened || !returnTo.current) return;
    const button = document.getElementById(returnTo.current) ?? document.getElementById(returnTo.current.replace(/-results$/, ''));
    button?.focus();
    returnTo.current = null;
  }, [opened]);

  const updateGame = useCallback((game: Game) => {
    setPage(current => current && {
      ...current,
      items: current.items.map(item => gameKey(item) === gameKey(game) ? game : item),
    });
  }, []);

  function fetchPage(cursor?: string) {
    setFailed(false);
    setPending(true);
    setRequest({ cursor });
  }

  function open(game: Game, results = false) {
    returnTo.current = archiveGameButtonId(game, results);
    setOpened({ game, results });
  }

  if (opened) return <ArchiveDetail api={api} profile={profile} game={opened.game} focusResults={opened.results}
    personal={tab === 'mine'} accessError={accessError} updateGame={updateGame} close={() => setOpened(undefined)} />;

  return (
    <>
      {months(page?.items ?? []).map(([month, games]) => (
        <section key={month} aria-labelledby={`archive-month-${month}`}>
          <h2 className="archive-month" id={`archive-month-${month}`}>{monthFormat.format(month).replace(/ г\.$/, '')}</h2>
          <ul className="games">
            {games.map(game => <li key={gameKey(game)}>
              <ArchiveCard game={game} personal={tab === 'mine'} onOpen={() => open(game)} onResults={() => open(game, true)} />
            </li>)}
          </ul>
        </section>
      ))}
      {pending && <StateMessage kind="loading" title="Загружаем архив…" />}
      {failed && <StateMessage kind="error" title="Не удалось загрузить архив"
        action={{ label: 'Повторить', onClick: () => fetchPage(request.cursor) }} />}
      {!pending && !failed && page?.nextCursor && (
        <button className="action archive-more" type="button" onClick={() => fetchPage(page.nextCursor ?? undefined)}>Показать ещё</button>
      )}
      {!pending && !failed && page && !page.nextCursor && page.items.length === 0 && (
        <StateMessage kind="empty" title="В архиве пока нет игр" action={{ label: 'К расписанию', onClick: showSchedule }} />
      )}
    </>
  );
}

function ArchiveDetail({ api, profile, game, personal, focusResults, accessError, updateGame, close }: {
  api: Client;
  profile: ArchiveProps['profile'];
  game: Game;
  personal: boolean;
  focusResults: boolean;
  accessError: ArchiveProps['accessError'];
  updateGame: (game: Game) => void;
  close: () => void;
}) {
  const [detail, setDetail] = useState<Schema['GameDetail']>();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const back = useRef<HTMLButtonElement>(null);

  useLayoutEffect(() => { back.current?.focus(); }, []);

  useEffect(() => {
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGame(api, game, signal).then(value => {
      if (signal.aborted) return;
      if (!isArchivedGame(value.game) || !value.snapshot) throw new Error('В архиве нет снимка игры');
      setDetail(value);
      setFailed(false);
      updateGame(value.game);
    }).catch(error => {
      if (signal.aborted || accessError(error)) return;
      setDetail(undefined);
      setFailed(true);
    });
    return () => controller.abort();
  }, [api, profile, game, attempt, accessError, updateGame]);

  return (
    <div className="game-archive">
      <button ref={back} className="game-text-action" type="button" onClick={close}>К архиву</button>
      {failed && <StateMessage kind="error" title="Не удалось загрузить игру"
        action={{ label: 'Повторить', onClick: () => { setFailed(false); setAttempt(value => value + 1); } }} />}
      {!detail && !failed && <StateMessage kind="loading" title="Загружаем карточку…" />}
      {detail && <ArchiveCard game={detail.game} personal={personal} detail={detail} focusResults={focusResults} />}
    </div>
  );
}
