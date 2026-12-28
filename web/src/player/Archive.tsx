import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from 'react';
import { canEditGameResult, isArchivedGame, loadArchivedGame, loadArchivePage } from '../api/archive';
import type { Client, Schema } from '../api/client';
import { gameKey } from '../api/games';
import { GameResults } from '../captain/GameResults';
import { ArchiveCard, archiveGameButtonId } from '../shared/ArchiveCard';
import { StateMessage } from '../shared/StateMessage';
import { watchActivity } from '../telegram/session';
import type { Session } from '../telegram/session';
import { localDay } from './GameDays';
import './archive.css';

type Game = Schema['Game'];
type ArchiveProps = {
  session: Session;
  profile: { me: Schema['Me']; signal: AbortSignal };
  tab: 'mine' | 'all';
  filter: string;
  accessError: (error: unknown) => boolean;
  showSchedule: () => void;
  resetTeam: () => void;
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
  if (personalTeam && !profile.me.teams.some(team => team.teamId === personalTeam)) setPersonalTeam('');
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
      <ArchiveFeed key={`${tab}/${filter}`} {...props} filter={filter}
        resetTeam={tab === 'mine' ? () => setPersonalTeam('') : props.resetTeam} />
    </div>
  );
}

type ArchivePage = Schema['GamesPage'] & { depth: number; signal: AbortSignal };

function ArchiveFeed({ session, profile, tab, filter, accessError, showSchedule, resetTeam }: ArchiveProps) {
  const { api, telegram } = session;
  const [page, setPage] = useState<ArchivePage>();
  const members = new Map(profile.me.teams.map(team => [team.teamId, team.memberId]));
  const [request, setRequest] = useState({ depth: 1, members });
  const [pending, setPending] = useState(true);
  const [failed, setFailed] = useState(false);
  const [opened, setOpened] = useState<{ game: Game; results: boolean }>();
  const returnTo = useRef<string>(null);
  const loading = useRef<AbortController>(null);
  const latestProfileSignal = useEffectEvent(() => profile.signal);

  // A poll with the same access must not interrupt slow cursor requests.
  useLayoutEffect(() => {
    function cancel() {
      loading.current?.abort();
      loading.current = null;
    }
    const unwatch = watchActivity(telegram, active => { if (!active) cancel(); });
    return () => { unwatch(); cancel(); };
  }, [telegram, opened, request]);

  useEffect(() => {
    if (opened || profile.signal.aborted || loading.current) return;
    // Only "Show more" may reuse a cursor. A new profile refreshes every visible
    // page from the start, so moved or removed games cannot leave stale entries.
    const current = page?.signal === profile.signal ? page : undefined;
    if (current && current.depth >= request.depth) return;
    loading.current = new AbortController();
    const { signal } = loading.current;

    async function load() {
      const unique = new Map(current?.items.map(game => [gameKey(game), game]));
      let cursor = current?.nextCursor;
      for (let depth = current?.depth ?? 0; depth < request.depth; depth++) {
        const next = await loadArchivePage(api, tab, filter, cursor ?? undefined, signal);
        signal.throwIfAborted();
        for (const game of next.items) {
          if (isArchivedGame(game) && request.members.has(game.teamId) && (!filter || game.teamId === filter)
            && !unique.has(gameKey(game))) unique.set(gameKey(game), game);
        }
        cursor = next.nextCursor;
        if (!cursor) break;
      }
      setPage({ items: [...unique.values()], nextCursor: cursor ?? null, depth: request.depth, signal: latestProfileSignal() });
      setFailed(false);
      setPending(false);
    }

    void load().catch(error => {
      if (signal.aborted || accessError(error)) return;
      setPending(false);
      setFailed(true);
    }).finally(() => {
      if (!signal.aborted) loading.current = null;
    });
  }, [api, tab, filter, profile, request, page, opened, accessError]);

  useLayoutEffect(() => {
    if (opened || pending || !returnTo.current) return;
    const button = document.getElementById(returnTo.current) ?? document.getElementById(returnTo.current.replace(/-results$/, ''));
    button?.focus();
    returnTo.current = null;
  }, [opened, pending]);

  const updateGame = useCallback((game: Game) => {
    setPage(current => current && {
      ...current,
      items: current.items.map(item => gameKey(item) === gameKey(game) ? game : item),
    });
  }, []);

  function fetchPage(depth: number) {
    setFailed(false);
    setPending(true);
    setRequest({ depth, members });
  }

  function open(game: Game, results = false) {
    returnTo.current = archiveGameButtonId(game, results);
    setOpened({ game, results });
  }

  // Invalidate all cached pages and cursors before rendering a new set of
  // memberships. Only a change to the game's own membership ends its draft.
  const previous = request.members;
  if (members.size !== previous.size || [...members].some(([team, id]) => previous.get(team) !== id)) {
    setPage(undefined);
    fetchPage(1);
    if (opened && previous.get(opened.game.teamId) !== members.get(opened.game.teamId)) setOpened(undefined);
  }

  if (opened) return <ArchiveDetail api={api} profile={profile} game={opened.game} editFromList={opened.results}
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
        action={{ label: 'Повторить', onClick: () => fetchPage(request.depth) }} />}
      {!pending && !failed && page?.nextCursor && (
        <button className="action archive-more" type="button" onClick={() => fetchPage(request.depth + 1)}>Показать ещё</button>
      )}
      {!pending && !failed && page && !page.nextCursor && page.items.length === 0 && (
        <>
          <StateMessage kind="empty" title="В архиве пока нет игр" action={{ label: 'К расписанию', onClick: showSchedule }} />
          {filter && <button className="game-text-action" type="button" onClick={resetTeam}>Сбросить фильтры</button>}
        </>
      )}
    </>
  );
}

function ArchiveDetail({ api, profile, game, personal, editFromList, accessError, updateGame, close }: {
  api: Client;
  profile: ArchiveProps['profile'];
  game: Game;
  personal: boolean;
  editFromList: boolean;
  accessError: ArchiveProps['accessError'];
  updateGame: (game: Game) => void;
  close: () => void;
}) {
  const [detail, setDetail] = useState<Schema['GameDetail']>();
  const [editing, setEditor] = useState<'list' | 'card' | undefined>(editFromList ? 'list' : undefined);
  const [focusResults, setFocusResults] = useState(false);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const back = useRef<HTMLButtonElement>(null);

  useLayoutEffect(() => { back.current?.focus(); }, []);

  const applyDetail = useCallback((value: Schema['GameDetail']) => {
    setDetail(value);
    setFailed(false);
    updateGame(value.game);
  }, [updateGame]);

  const viewResults = useCallback((value: Schema['GameDetail']) => {
    applyDetail(value);
    setEditor(undefined);
    setFocusResults(true);
  }, [applyDetail]);

  useEffect(() => {
    if (editing) return;
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadArchivedGame(api, game, signal).then(value => {
      if (!signal.aborted) applyDetail(value);
    }).catch(error => {
      if (signal.aborted || accessError(error)) return;
      setFailed(true);
    });
    return () => controller.abort();
  }, [api, profile, game, attempt, accessError, applyDetail, editing]);

  if (editing) return <GameResults api={api} game={game} profileSignal={profile.signal} accessError={accessError} onLoad={value => {
    if (canEditGameResult(value.game)) applyDetail(value);
    else viewResults(value);
  }} onSaved={viewResults} backLabel={editing === 'list' ? 'К архиву' : 'К карточке игры'} onBack={() => {
    if (editing === 'list') close();
    else {
      setEditor(undefined);
      setFocusResults(true);
    }
  }} />;

  return (
    <div className="game-archive">
      <button ref={back} className="game-text-action" type="button" onClick={close}>К архиву</button>
      {failed && <StateMessage kind="error" title="Не удалось загрузить игру"
        action={{ label: 'Повторить', onClick: () => { setFailed(false); setAttempt(value => value + 1); } }} />}
      {!detail && !failed && <StateMessage kind="loading" title="Загружаем карточку…" />}
      {detail && <ArchiveCard game={detail.game} personal={personal} detail={detail} focusResults={focusResults}
        onResults={() => { setFailed(false); setEditor('card'); }} />}
    </div>
  );
}
