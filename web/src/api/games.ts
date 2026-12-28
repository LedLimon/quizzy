import type { Client, Schema } from './client';

export type ScheduleItem = { game: Schema['Game']; overlaps?: Schema['PersonalPage']['items'][number]['overlaps'] };
export type GameTarget = Pick<Schema['Game'], 'teamId' | 'gameId'>;
export type RegistrationIntent = GameTarget & { registrationId?: string };

const gameRoute = '/teams/{teamId}/games/{gameId}';
const registrationRoute = '/teams/{teamId}/games/{gameId}/registrations/me';

export function gameKey({ teamId, gameId }: GameTarget) {
  return teamId + '/' + gameId;
}

export function loadGame(api: Client, { teamId, gameId }: GameTarget, signal: AbortSignal) {
  return api.get(gameRoute, { path: { teamId, gameId } }, signal);
}

export function prepareRegistration(api: Client, { teamId, gameId, registrationId }: RegistrationIntent) {
  const path = { teamId, gameId };
  return registrationId
    ? api.command('delete', registrationRoute, { path, query: { registrationId } })
    : api.command('put', registrationRoute, { path });
}

export function activeRegistration(game: Schema['Game']) {
  return game.myRegistration?.status === 'LEFT' ? null : game.myRegistration;
}

export function applyRegistration(game: Schema['Game'], result: Schema['RegistrationChange']): Schema['Game'] {
  const myRegistration = result.registration.status === 'LEFT' ? null : result.registration;
  return {
    ...game,
    myRegistration,
    roster: result.roster,
    rosterVersion: result.rosterVersion,
    bookingStatus: result.bookingStatus,
    actions: {
      ...game.actions,
      canJoin: !myRegistration && (game.waitlistEnabled || result.roster.mainCount < result.roster.capacity),
      canLeave: !!myRegistration,
      warnBeforeLeave: myRegistration?.status === 'MAIN' && result.bookingStatus === 'CONFIRMED',
    },
  };
}

export async function loadGames(api: Client, tab: 'mine' | 'all', teamId: string, signal: AbortSignal) {
  const games: ScheduleItem[] = [];
  let cursor: string | undefined;
  do {
    if (tab === 'mine') {
      const page = await api.get('/me/games', { query: { cursor } }, signal);
      games.push(...page.items);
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
