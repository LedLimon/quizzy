import type { Client, Schema } from './client';
import { loadGame } from './games';
import type { GameTarget } from './games';

export function isArchivedGame(game: Schema['Game']) {
  return game.status === 'FINISHED' || game.status === 'CANCELLED';
}

export function canEditGameResult(game: Schema['Game']) {
  return game.status === 'FINISHED' && game.canEditResult;
}

export async function loadArchivedGame(api: Client, game: GameTarget, signal: AbortSignal) {
  const detail = await loadGame(api, game, signal);
  if (!isArchivedGame(detail.game) || !detail.snapshot) throw new Error('В архиве нет снимка игры');
  return { ...detail, snapshot: detail.snapshot };
}

export async function loadArchivePage(api: Client, tab: 'mine' | 'all', teamId: string, cursor: string | undefined, signal: AbortSignal) {
  const query = { view: 'archive' as const, teamId: teamId || undefined, cursor };
  if (tab === 'mine') {
    const page = await api.get('/me/games', { query }, signal);
    return { items: page.items.map(({ game }) => game).filter(game => game.myRegistration !== null), nextCursor: page.nextCursor };
  }
  return api.get('/games', { query }, signal);
}
