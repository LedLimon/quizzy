import { useEffect, useMemo, useRef, useState } from 'react';
import { isArchivedGame } from '../api/archive';
import type { Schema } from '../api/client';
import { activeRegistration, canJoin, gameKey, isNotFound, loadGame, loadGames } from '../api/games';
import type { ScheduleItem } from '../api/games';
import { ManagedGame } from '../captain/Schedule';
import { Tasks } from '../captain/Tasks';
import { ArchiveCard } from '../shared/ArchiveCard';
import { GameCard } from '../shared/GameCard';
import { StateMessage } from '../shared/StateMessage';
import type { Session } from '../telegram/session';
import { Archive } from './Archive';
import { GameActions } from './GameActions';
import { MyGames } from './MyGames';
import { TeamGames } from './TeamGames';
import { useRegistration } from './useRegistration';
import './player.css';

type Tab = 'mine' | 'all';
type Profile = { me: Schema['Me']; signal: AbortSignal };
type Game = Schema['Game'];
type Feed = { filter: string; items: ScheduleItem[] };
type Feeds = Partial<Record<Tab, Feed>>;
type Detail = { key: string; value?: Schema['GameDetail']; error?: string };

function older(game: Game, previous: Game) {
  return game.version < previous.version || game.rosterVersion < previous.rosterVersion;
}

function updateFeed(feed: Feed, tab: Tab, game: Game): Feed {
  if (feed.filter && feed.filter !== game.teamId) return feed;
  const key = gameKey(game);
  const item = feed.items.find(item => gameKey(item.game) === key);
  if (item && older(game, item.game)) return feed;
  if (game.status !== 'PUBLISHED' || (tab === 'mine' && !activeRegistration(game))) {
    return {
      ...feed,
      items: feed.items.filter(item => gameKey(item.game) !== key).map(item => ({
        ...item, overlaps: item.overlaps?.filter(other => gameKey(other) !== key),
      })),
    };
  }
  if (!item && tab === 'mine') return { ...feed, items: [...feed.items, { game }] };
  return { ...feed, items: feed.items.map(item => gameKey(item.game) === key ? { ...item, game } : item) };
}

function syncFeeds(feeds: Feeds, game: Game): Feeds {
  return {
    mine: feeds.mine && updateFeed(feeds.mine, 'mine', game),
    all: feeds.all && updateFeed(feeds.all, 'all', game),
  };
}

function syncDetail(current: Detail | undefined, game: Game) {
  const previous = current?.value;
  if (!current || !previous || current.key !== gameKey(game) || older(game, previous.game)) return current;
  const lineup = previous.game.rosterVersion === game.rosterVersion ? previous.lineup : null;
  const management = previous.game.version === game.version && game.actions.canManage ? previous.management : null;
  return { ...current, value: { ...previous, game, lineup, management } };
}

function overlapWarning(item?: ScheduleItem) {
  if (!item?.overlaps?.length) return undefined;
  const possible = item.game.myRegistration?.status === 'WAITLIST' || item.overlaps.some(other => other.status === 'WAITLIST');
  return possible ? 'Возможное пересечение по времени' : 'Пересечение по времени';
}

type PlayerGamesProps = {
  session: Session;
  profile: Profile;
  tab: Tab;
  filter: string;
  opened?: Game;
  open: (game: Game) => void;
  close: () => void;
  accessError: (error: unknown) => boolean;
  showAll: () => void;
  resetTeam: () => void;
};

export function PlayerGames(props: PlayerGamesProps) {
  const { session, profile, tab, filter, opened, close, accessError } = props;
  const [archived, setArchived] = useState(false);
  const scheduleButton = useRef<HTMLButtonElement>(null);
  const membership = JSON.stringify(profile.me.teams.map(team =>
    [team.teamId, team.memberId, team.role, team.canManageTeam]));

  // Archive permissions are refreshed per game. A role change alone must
  // not discard a results draft, but losing a membership clears its data.
  const archiveMembership = profile.me.teams.map(t => t.teamId + '/' + t.memberId).sort().join(',');

  function showArchive(next: boolean) {
    if (next === archived) return;
    close();
    setArchived(next);
  }

  return (
    <div className="player-games">
      {!opened && <div className="player-game-view" role="group" aria-label="Период игр">
        <button ref={scheduleButton} type="button" aria-pressed={!archived} onClick={() => showArchive(false)}>
          Расписание
        </button>
        <button type="button" aria-pressed={archived} onClick={() => showArchive(true)}>Архив</button>
      </div>}
      {archived && <Archive key={archiveMembership} session={session} profile={profile} tab={tab} filter={filter}
        resetTeam={props.resetTeam} accessError={accessError}
        showSchedule={() => { showArchive(false); scheduleButton.current?.focus(); }} />}
      <PlayerSchedule key={membership} {...props} archived={archived} />
    </div>
  );
}

function PlayerSchedule({ session, profile, tab, filter, opened, open, close, accessError, showAll, resetTeam,
  archived }: PlayerGamesProps & { archived: boolean }) {
  const [feeds, setFeeds] = useState<Feeds>({});
  const [failed, setFailed] = useState('');
  const [detail, setDetail] = useState<Detail>();
  const [revision, setRevision] = useState(0);
  const [overlapKeys, setOverlapKeys] = useState<Set<string>>();
  const [managing, setManaging] = useState<string>();
  const latest = useRef(0);
  const viewKey = JSON.stringify([tab, filter]);
  const items = feeds[tab]?.filter === filter ? feeds[tab].items : undefined;
  const listError = failed === viewKey;
  const requestKey = opened ? gameKey(opened) : '';
  const shownDetail = detail?.key === requestKey ? detail : undefined;

  function refresh() {
    latest.current++;
    setRevision(latest.current);
  }

  function update(game: Game) {
    setFeeds(current => syncFeeds(current, game));
    setDetail(current => syncDetail(current, game));
  }

  const registration = useRegistration(session.api, accessError, update, refresh);
  const { observe } = registration;

  useEffect(() => {
    if (archived) return;
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGames(session.api, tab, filter, signal).then(
      games => {
        if (signal.aborted || revision !== latest.current) return;
        const items = games.filter(({ game }) =>
          profile.me.teams.some(team => team.teamId === game.teamId) && (!filter || game.teamId === filter));
        let feed: Feed = { filter, items };
        for (const { game } of items) {
          const current = observe(game);
          if (current !== game) feed = updateFeed(feed, tab, current);
        }
        setFailed('');
        setFeeds(current => ({ ...current, [tab]: feed }));
        // The list and the detail request can fail independently. Use a
        // newer list result without discarding an equal, richer detail.
        setDetail(current => {
          if (!current?.value) return current;
          const next = feed.items.find(item => gameKey(item.game) === current.key)?.game;
          return next && older(current.value.game, next) ? syncDetail(current, next) : current;
        });
      },
      error => {
        if (!signal.aborted && revision === latest.current && !accessError(error)) setFailed(viewKey);
      },
    );
    return () => controller.abort();
  }, [session, profile, tab, filter, viewKey, revision, accessError, observe, archived]);

  useEffect(() => {
    if (!opened) return;
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGame(session.api, opened, signal).then(
      value => {
        if (signal.aborted || revision !== latest.current) return;
        if (!value.game.actions.canManage || !value.management) setManaging(undefined);
        const game = observe(value.game);
        setFeeds(current => syncFeeds(current, game));
        if (game !== value.game) {
          setDetail({ key: requestKey, value: { ...value, game, lineup: null, management: null } });
          return;
        }
        setDetail({ key: requestKey, value });
      },
      error => {
        if (signal.aborted || revision !== latest.current) return;
        if (isNotFound(error)) {
          setDetail({ key: requestKey, error: 'Игра больше недоступна' });
        } else if (!accessError(error)) {
          setDetail(current => ({
            key: requestKey,
            value: current?.key === requestKey ? current.value : undefined,
            error: 'Не удалось обновить карточку игры',
          }));
        }
      },
    );
    return () => controller.abort();
  }, [session, profile, opened, requestKey, revision, accessError, observe]);

  function openCard(game: Game) {
    setDetail(undefined);
    setManaging(undefined);
    open(game);
  }

  function showOverlap(item: ScheduleItem) {
    setOverlapKeys(new Set([gameKey(item.game), ...(item.overlaps ?? []).map(gameKey)]));
    close();
  }

  function renderAction(game: Game) {
    const state = registration.actions[gameKey(game)];
    if (canJoin(game) || game.actions.canLeave || state?.notice || state?.pending) {
      return <GameActions game={game} registration={registration} />;
    }
  }

  function renderCard(item: ScheduleItem, featured: boolean) {
    return <GameCard game={item.game} featured={featured} overlap={overlapWarning(item)}
      onOpen={() => openCard(item.game)} action={renderAction(item.game)} />;
  }

  const selectedItem = items?.find(item => gameKey(item.game) === requestKey);
  const gameDetail = shownDetail?.value;
  const game = gameDetail?.game;
  const team = profile.me.teams.find(t => t.teamId === game?.teamId);
  const now = Date.now();
  const canEdit = game?.actions.canManage && game.status === 'PUBLISHED' && !!shownDetail?.value?.management &&
    (Date.parse(game.conditions.startsAt) > now || game.actions.canCancel) &&
    (team?.canManageTeam || game.captain?.memberId === team?.memberId);
  const selectedTeam = profile.me.teams.find(t => t.teamId === filter);
  const assigned = useMemo(() => items?.map(item => item.game).filter(g =>
    g.teamId === filter && g.actions.canManage && g.captain?.memberId === selectedTeam?.memberId) ?? [],
  [items, filter, selectedTeam]);

  // Keep the registration command and its retry key alive while the archive is open.
  if (archived) return null;

  return (
    <div className="player-games">
      {registration.notice && <p className="registration-result" role="status">{registration.notice}</p>}
      {!opened && selectedTeam && !selectedTeam.canManageTeam && assigned.length > 0 &&
        <Tasks key={filter} team={selectedTeam} api={session.api} games={assigned} accessError={accessError}
          open={id => {
            const target = assigned.find(g => g.gameId === id);
            if (target) { openCard(target); setManaging(gameKey(target)); }
          }} />}
      <TeamGames items={items} renderCard={renderCard} now={now}
        teamId={filter} resetTeam={resetTeam} hidden={tab !== 'all' || !!opened} />
      {opened ? (
        <div className="opened-game">
          <button type="button" className="game-text-action" onClick={close}>
            К расписанию
          </button>
          {shownDetail?.error && <StateMessage kind="error" title={shownDetail.error}
            action={{ label: 'Повторить', onClick: refresh }} />}
          {!shownDetail && <StateMessage kind="loading" title="Загружаем карточку…" />}
          {game && team && canEdit && managing === requestKey && (
            <ManagedGame key={requestKey} team={team} api={session.api} gameId={game.gameId}
              accessError={accessError} close={() => { setManaging(undefined); refresh(); }} />
          )}
          {game && (isArchivedGame(game) ? (
            <ArchiveCard game={game} personal={tab === 'mine'} detail={gameDetail} />
          ) : (
            <GameCard game={game} details={gameDetail} overlap={overlapWarning(selectedItem)}
              onShowOverlap={selectedItem ? () => showOverlap(selectedItem) : undefined}
              action={renderAction(game)} manage={canEdit && (
                <button className="game-text-action" type="button" onClick={() => setManaging(requestKey)}>
                  Управлять игрой
                </button>
              )} />
          ))}
        </div>
      ) : (
        <>
          {listError && <StateMessage kind="error" title="Не удалось загрузить игры"
            action={{ label: 'Повторить', onClick: refresh }} />}
          {!items && !listError && <StateMessage kind="loading" title="Загружаем игры…" />}
          {tab === 'mine' && items && <MyGames items={items} renderCard={renderCard} now={now}
            showAll={showAll} overlapKeys={overlapKeys} clearOverlap={() => setOverlapKeys(undefined)} />}
        </>
      )}
    </div>
  );
}
