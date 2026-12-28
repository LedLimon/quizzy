import type { Client, Schema } from './client';

export function isArchivedGame(game: Schema['Game']) {
  return game.status === 'FINISHED' || game.status === 'CANCELLED';
}

export async function loadArchivePage(api: Client, tab: 'mine' | 'all', teamId: string, cursor: string | undefined, signal: AbortSignal) {
  const query = { view: 'archive' as const, teamId: teamId || undefined, cursor };
  if (tab === 'mine') {
    const page = await api.get('/me/games', { query }, signal);
    return { items: page.items.map(({ game }) => game).filter(game => game.myRegistration !== null), nextCursor: page.nextCursor };
  }
  return api.get('/games', { query }, signal);
}
