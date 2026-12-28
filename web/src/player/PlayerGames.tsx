import { useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Schema } from '../api/client';
import { activeRegistration, gameKey, loadGame, loadGames } from '../api/games';
import type { GameTarget, ScheduleItem } from '../api/games';
import { GameCard } from '../shared/GameCard';
import { StateMessage } from '../shared/StateMessage';
import type { Session } from '../telegram/session';
import { GameActions } from './GameActions';
import { MyGames } from './MyGames';
import { TeamGames } from './TeamGames';
import { useRegistration } from './useRegistration';
import './player.css';

type Tab = 'mine' | 'all';
type Profile = { me: Schema['Me']; signal: AbortSignal };
type Game = Schema['Game'];
type Feed = { filter: string; items: ScheduleItem[] };
type Detail = { key: string; value?: Schema['GameDetail']; error?: string };

function updateFeed(feed: Feed | undefined, tab: Tab, game: Game): Feed | undefined {
  if (!feed || (feed.filter && feed.filter !== game.teamId)) return feed;
  const key = gameKey(game);
  const item = feed.items.find(item => gameKey(item.game) === key);
  if (item && item.game.rosterVersion > game.rosterVersion) return feed;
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

function overlapWarning(item?: ScheduleItem) {
  if (!item?.overlaps?.length) return undefined;
  const possible = item.game.myRegistration?.status === 'WAITLIST' || item.overlaps.some(other => other.status === 'WAITLIST');
  return possible ? 'Возможное пересечение по времени' : 'Пересечение по времени';
}

export function PlayerGames({ session, profile, tab, filter, opened, open, close, accessError, showAll, resetTeam, onManageGame }: {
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
  onManageGame?: (target: GameTarget) => void;
}) {
  const [feeds, setFeeds] = useState<Partial<Record<Tab, Feed>>>({});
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
    setFeeds(current => ({
      mine: updateFeed(current.mine, 'mine', game),
      all: updateFeed(current.all, 'all', game),
    }));
    setDetail(current => {
      const previous = current?.value;
      if (!current || !previous || current.key !== gameKey(game) || previous.game.rosterVersion > game.rosterVersion) return current;
      const lineup = previous.game.rosterVersion === game.rosterVersion ? previous.lineup : null;
      return { ...current, value: { ...previous, game, lineup } };
    });
  }

  const registration = useRegistration(session.api, accessError, update, refresh);

  useEffect(() => {
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGames(session.api, tab, filter, signal).then(
      games => {
        if (signal.aborted || revision !== latest.current) return;
        const items = games.filter(({ game }) =>
          profile.me.teams.some(team => team.teamId === game.teamId) && (!filter || game.teamId === filter));
        setFailed('');
        setFeeds(current => ({ ...current, [tab]: { filter, items } }));
      },
      error => {
        if (!signal.aborted && revision === latest.current && !accessError(error)) setFailed(viewKey);
      },
    );
    return () => controller.abort();
  }, [session, profile, tab, filter, viewKey, revision, accessError]);

  useEffect(() => {
    if (!opened) return;
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGame(session.api, opened, signal).then(
      value => {
        if (signal.aborted || revision !== latest.current) return;
        setDetail({ key: requestKey, value });
      },
      error => {
        if (signal.aborted || revision !== latest.current) return;
        if (error instanceof ApiError && error.status === 404) {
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
  }, [session, profile, opened, requestKey, revision, accessError]);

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
    if (game.actions.canJoin || game.actions.canLeave || state?.notice || state?.pending) {
      return <GameActions game={game} registration={registration} />;
    }
  }

  function renderCard(item: ScheduleItem, featured: boolean) {
    return <GameCard game={item.game} featured={featured} overlap={overlapWarning(item)}
      onOpen={() => openCard(item.game)} action={renderAction(item.game)} />;
  }

  const selectedItem = items?.find(item => gameKey(item.game) === requestKey);
  const game = shownDetail?.value?.game;
  const management = game?.actions.canManage ? shownDetail?.value?.management : null;
  const now = Date.now();

  return (
    <div className="player-games">
      {registration.notice && <p className="registration-result" role="status">{registration.notice}</p>}
      <TeamGames items={items} renderCard={renderCard} now={now}
        teamId={filter} resetTeam={resetTeam} hidden={tab !== 'all' || !!opened} />
      {opened ? (
        <div className="opened-game">
          <button type="button" className="game-text-action" onClick={managing ? () => setManaging(undefined) : close}>
            {managing ? 'К карточке игры' : 'К расписанию'}
          </button>
          {shownDetail?.error && <StateMessage kind="error" title={shownDetail.error}
            action={{ label: 'Повторить', onClick: refresh }} />}
          {!shownDetail && <StateMessage kind="loading" title="Загружаем карточку…" />}
          {game && managing === requestKey && management ? (
            <section className="game-management">
              <h2>Управление игрой</h2>
              <p>{game.conditions.title} · {game.teamName}</p>
              <p>Лимит команды · {management.capacity}</p>
              <p>Минимум для заявки · {game.minToBook}</p>
              {management.bookingDeadlineAt && <p>Срок брони · {new Intl.DateTimeFormat('ru-RU', {
                timeZone: game.timeZone, dateStyle: 'medium', timeStyle: 'short',
              }).format(new Date(management.bookingDeadlineAt))}</p>}
            </section>
          ) : game && (
            <GameCard game={game} details={shownDetail?.value} overlap={overlapWarning(selectedItem)}
              onShowOverlap={selectedItem ? () => showOverlap(selectedItem) : undefined}
              action={renderAction(game)} manage={game.actions.canManage && (
                <button className="game-text-action" type="button" onClick={() => {
                  if (onManageGame) onManageGame({ teamId: game.teamId, gameId: game.gameId });
                  else setManaging(requestKey);
                }}>Управлять игрой</button>
              )} />
          )}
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
