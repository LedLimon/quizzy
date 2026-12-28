import { expect, test, vi } from 'vitest';
import { createClient } from './client';
import type { Schema } from './client';
import { applyRegistration, canJoin, loadGames } from './games';
import games from '../../../contracts/examples/games.json';
import left from '../../../contracts/examples/left.json';

test('retry preserves the original registration, query, CSRF and key after timeout', async () => {
  const transport = vi.fn<typeof fetch>()
    .mockRejectedValueOnce(new DOMException('timeout', 'TimeoutError'))
    .mockResolvedValueOnce(Response.json({}))
    .mockResolvedValueOnce(Response.json({}));
  const client = createClient('csrf-test', transport);
  const route = '/teams/{teamId}/games/{gameId}/registrations/me';
  const path = { teamId: 'team', gameId: 'game' };
  const query = { registrationId: 'first', expectedStatus: 'WAITLIST' as const, expectedWarnBeforeLeave: false };
  const leave = client.command('delete', route, { path, query });
  await expect(leave()).rejects.toMatchObject({ name: 'TimeoutError' });
  query.registrationId = 'second';
  await leave();
  await client.command('delete', route, { path, query })();

  const [first, retry, next] = transport.mock.calls;
  expect(first[0]).toBe('/api/v1/teams/team/games/game/registrations/me?registrationId=first&expectedStatus=WAITLIST&expectedWarnBeforeLeave=false');
  expect(retry[0]).toBe(first[0]);
  expect(next[0]).toContain('registrationId=second');
  const headers = (call: typeof first) => new Headers(call[1]?.headers);
  expect(headers(first).get('X-CSRF-Token')).toBe('csrf-test');
  const key = headers(first).get('Idempotency-Key');
  expect(key).toBeTruthy();
  expect(headers(retry).get('Idempotency-Key')).toBe(key);
  expect(headers(next).get('Idempotency-Key')).not.toBe(key);
  expect(retry[1]?.signal).not.toBe(first[1]?.signal);
});

test('follows opaque cursors with the same team and preserves API errors', async () => {
  const transport = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ ...games, nextCursor: 'a+&' }))
    .mockResolvedValueOnce(Response.json({ items: [], nextCursor: null }))
    .mockResolvedValueOnce(Response.json({ code: 'NOT_FOUND' }, { status: 404 }));
  const client = createClient('csrf-test', transport);
  const result = await loadGames(client, 'all', 'team', new AbortController().signal);
  expect(result.map(item => item.game)).toEqual(games.items);
  expect(transport.mock.calls[1][0]).toBe('/api/v1/games?teamId=team&cursor=a%2B%26');
  await expect(client.get('/me', {})).rejects.toMatchObject({ status: 404, detail: { code: 'NOT_FOUND' } });
});

test('a late registration response cannot undo a more recent roster or booking', () => {
  const game = structuredClone(games.items[0]) as Schema['Game'];
  const result = structuredClone(left) as Schema['RegistrationChange'];
  game.rosterVersion = result.rosterVersion + 1;
  game.bookingStatus = 'DECLINED';
  game.confirmedSeats = null;
  game.actions.warnBeforeLeave = false;
  expect(applyRegistration(game, result)).toEqual(game);
});

test('a departure never grants permissions while a confirmed game remains over capacity', () => {
  const game = structuredClone(games.items[0]) as Schema['Game'];
  const result = structuredClone(left) as Schema['RegistrationChange'];
  game.confirmedSeats = game.roster.capacity = result.roster.capacity = 4;
  result.roster.mainCount = 5;
  const updated = applyRegistration(game, result);
  expect(updated.actions).toMatchObject({ canJoin: false, canLeave: false, warnBeforeLeave: false });
  expect(updated.estimate).toBeNull();
  updated.actions.canJoin = true;
  expect(canJoin(updated)).toBe(false);
  updated.roster.mainCount = 4;
  expect(canJoin(updated)).toBe(true);
});
