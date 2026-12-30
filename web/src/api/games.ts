import { ApiError } from './client';
import type { Client, Schema } from './client';

export type ScheduleItem = { game: Schema['Game'] };
export type GameTarget = Pick<Schema['Game'], 'teamId' | 'gameId'>;

const gameRoute = '/teams/{teamId}/games/{gameId}';
const registrationRoute = '/teams/{teamId}/games/{gameId}/registrations/me';

export function gameKey({ teamId, gameId }: GameTarget) {
  return teamId + '/' + gameId;
}

export async function loadGame(api: Client, { teamId, gameId }: GameTarget, signal: AbortSignal) {
  const detail = await api.get(gameRoute, { path: { teamId, gameId } }, signal);
  if (detail.game.teamId !== teamId || detail.game.gameId !== gameId) throw new ApiError(403);
  return detail;
}

export function isNotFound(error: unknown) {
  return error instanceof ApiError && error.status === 404 && error.detail?.code === 'NOT_FOUND';
}

export function prepareRegistration(api: Client, { teamId, gameId, myRegistration, actions }: Schema['Game']) {
  const path = { teamId, gameId };
  if (!myRegistration || myRegistration.status === 'LEFT') {
    return api.command('put', registrationRoute, { path });
  }
  return api.command('delete', registrationRoute, { path, query: {
    registrationId: myRegistration.registrationId,
    expectedStatus: myRegistration.status,
    expectedWarnBeforeLeave: actions.warnBeforeLeave,
  } });
}

export function activeRegistration(game: Schema['Game']) {
  return game.myRegistration?.status === 'LEFT' ? null : game.myRegistration;
}

export function canJoin(game: Schema['Game']) {
  return game.actions.canJoin && game.bookingStatus !== 'DECLINED'
    && (game.roster.availableSeats > 0 || game.roster.canWaitlist);
}

export function requiresCaptainToLeave(game: Schema['Game'], now: number) {
  const untilStart = Date.parse(game.conditions.startsAt) - now;
  return game.status === 'PUBLISHED' && activeRegistration(game)?.status === 'MAIN'
    && !game.actions.canLeave && untilStart > 0 && untilStart <= 60 * 60 * 1000;
}

export function hasFreeSeat(game: Schema['Game'], now: number) {
  return game.status === 'PUBLISHED' && Date.parse(game.conditions.startsAt) > now
    && game.bookingStatus !== 'DECLINED' && game.roster.availableSeats > 0;
}

export function applyRegistration(game: Schema['Game'], result: Schema['RegistrationChange']): Schema['Game'] {
  if (result.rosterVersion <= game.rosterVersion) return game;
  // The mutation contains neither a new price estimate nor the caller's permissions.
  // Wait for the next card or schedule response before offering another action.
  return {
    ...game,
    myRegistration: result.registration.status === 'LEFT' ? null : result.registration,
    roster: result.roster,
    rosterVersion: result.rosterVersion,
    bookingStatus: result.bookingStatus,
    estimate: null,
    actions: { ...game.actions, canJoin: false, canLeave: false, warnBeforeLeave: false },
  };
}

export async function loadGames(api: Client, tab: 'mine' | 'all', teamId: string, signal: AbortSignal) {
  const games: ScheduleItem[] = [];
  let cursor: string | undefined;
  do {
    if (tab === 'mine') {
      const page = await api.get('/me/games', { query: { cursor } }, signal);
      games.push(...page.items.map(({ game }) => ({ game })));
      cursor = page.nextCursor ?? undefined;
    } else {
      const page = await api.get('/games', { query: { teamId: teamId || undefined, cursor } }, signal);
      games.push(...page.items.map(game => ({ game })));
      cursor = page.nextCursor ?? undefined;
    }
    signal.throwIfAborted();
  } while (cursor);
  return games;
}
