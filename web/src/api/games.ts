import type { Client, Schema } from './client';

export type ScheduleItem = { game: Schema['Game']; overlaps?: Schema['PersonalPage']['items'][number]['overlaps'] };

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
