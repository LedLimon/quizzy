import type { Client, Schema } from './client';
import { ApiError } from './client';

export function settingsApi(api: Client, teamId: string) {
  const path = { teamId };
  return {
    read: (signal: AbortSignal) => api.get('/teams/{teamId}/settings', { path }, signal),
    save: (body: Schema['EditSettings']) => api.command('patch', '/teams/{teamId}/settings', { path, body }),
    async members(signal: AbortSignal) {
      const { items } = await api.get('/teams/{teamId}/members', { path }, signal);
      signal.throwIfAborted();
      return items;
    },
    captains: (body: Schema['CaptainChanges']) => api.command('patch', '/teams/{teamId}/members', { path, body }),
    role: (id: string, body: Schema['RoleChange']) =>
      api.command('patch', '/teams/{teamId}/members/{id}', { path: { teamId, id }, body }),
    templates: (signal: AbortSignal) => api.get('/teams/{teamId}/templates', { path, query: { includeHistory: true } }, signal),
    template: (key: string, body: Schema['SaveTemplate']) =>
      api.command('put', '/teams/{teamId}/templates/{key}', { path: { teamId, key }, body }),
    async publications(signal: AbortSignal) {
      const { items } = await api.get('/teams/{teamId}/publications', { path }, signal);
      signal.throwIfAborted();
      if (items.some(item => item.teamId !== teamId)) throw new ApiError(403);
      return items;
    },
    async published(signal: AbortSignal) {
      const query = { from: new Date().toISOString() };
      const { items } = await api.get('/teams/{teamId}/manage/games', { path, query }, signal);
      return items.filter(g => g.teamId === teamId && g.actions.canManage && g.status === 'PUBLISHED' &&
        Date.parse(g.conditions.startsAt) > Date.now());
    },
    edit(game: Schema['Game'], fields: Schema['GameFields']) {
      const { gameId, version, conditions } = game;
      const send = api.command('patch', '/teams/{teamId}/games/{gameId}', {
        path: { teamId, gameId }, body: { expectedVersion: version, confirmedStartsAt: conditions.startsAt, fields },
      });
      return async (signal: AbortSignal) => {
        const { game } = await send(signal);
        if (game.teamId !== teamId || game.gameId !== gameId) throw new ApiError(403);
      };
    },
  };
}
