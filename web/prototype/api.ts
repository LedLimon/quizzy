import type { Schema } from '../src/api/client';
import profile from '../../contracts/examples/me.json';
import { archive, catalog, createDraft, edit, history, id, matches, members, north, now, publication,
  publications, published, settings, teams, templates, type Match } from './model';
import { message } from './message';
import { allocate, refresh, register } from './roster';

export function setRole(role: Schema['Role']) {
  north.role = role;
  north.canManageTeam = role !== 'PLAYER';
  north.canChangeRoles = north.canDisconnect = role === 'ADMIN';
  members.find(p => p.memberId === north.memberId)!.role = role;
  for (const m of matches) refresh(m);
  for (const { game } of archive) {
    game.canEditResult = game.teamId === north.teamId && game.status === 'FINISHED' &&
      (north.canManageTeam || game.captain?.memberId === north.memberId);
  }
}

export function batch(ids: string[]) {
  return matches.filter(m => ids.includes(m.game.gameId))
    .sort((a, b) => Date.parse(a.game.conditions.startsAt) - Date.parse(b.game.conditions.startsAt));
}

function tasks(games: Schema['Game'][]) {
  const items: Schema['Task'][] = [];
  for (const g of games) {
    if (g.status !== 'PUBLISHED' || !g.actions.canManage) continue;
    const count = g.roster.mainCount;
    const task = { taskId: g.gameId, teamId: g.teamId, gameId: g.gameId, assigneeId: g.captain?.memberId ?? null,
      dueAt: null, version: 1, status: 'OPEN' as const, decisions: [], sourceChange: null };
    if (g.bookingStatus === 'NOT_REQUESTED' && count >= g.minToBook) {
      items.push({ ...task, kind: 'BOOK_NOW', urgent: false, message: 'В составе ' + count + '. Минимум для брони набран' });
    } else if (g.bookingStatus === 'DECLINED') {
      items.push({ ...task, kind: 'BOOKING_DECLINED', urgent: true,
        message: 'В брони отказано. Повтори заявку, перенеси или отмени игру' });
    }
  }
  return { items };
}

function cancel(m: Match, reason: string | null) {
  const { game, lineup } = m;
  game.status = 'CANCELLED';
  game.archivedAt = now();
  game.cancellationReason = reason;
  game.version++;
  refresh(m);
  game.actions.canManage = false;
  const detail = { game, snapshot: { frozenAt: game.archivedAt, captain: game.captain, lineup }, lineup: null, management: null };
  archive.unshift(detail);
  matches.splice(matches.indexOf(m), 1);
  return detail;
}

function changeRole(memberId: string, role: Schema['Role']) {
  const member = members.find(p => p.memberId === memberId)!;
  member.role = role;
  member.version!++;
  if (memberId === north.memberId) setRole(role);
  return member;
}

const conflict = (code: string) => Response.json({ code }, { status: 409 });

function handle(url: URL, method: string, body: string) {
  const path = url.pathname.slice('/api/v1'.length);
  const query = url.searchParams;
  const input = JSON.parse(body || '{}');
  const write = method !== 'GET';
  const inPeriod = (c: Schema['Conditions']) => (!query.has('from') || Date.parse(c.startsAt) >= Date.parse(query.get('from')!))
    && (!query.has('to') || Date.parse(c.startsAt) < Date.parse(query.get('to')!));
  const ok = (value: unknown) => Response.json(value);
  if (path === '/auth/telegram') return ok({ csrfToken: 'demo', expiresAt: new Date(Date.now() + 86400000).toISOString() });
  if (path === '/auth/logout') return new Response(null, { status: 204 });
  if (path === '/me') return ok({ ...profile, teams });
  if (path === '/games' || path === '/me/games') {
    const source = query.get('view') === 'archive' ? archive : matches.filter(m => m.game.status === 'PUBLISHED');
    const games = source.map(m => m.game).filter(g => teams.some(t => t.teamId === g.teamId) &&
      (!query.has('teamId') || query.get('teamId') === g.teamId) &&
      (query.get('available') !== 'true' || query.get('view') === 'archive' || g.roster.availableSeats > 0));
    return ok({ items: path === '/games' ? games : games.filter(g => g.myRegistration).map(game => ({ game, overlaps: [] })),
      nextCursor: null });
  }

  const [, , teamId, area, key, action, target] = path.split('/');
  const games = matches.map(m => m.game).filter(g => g.teamId === teamId);
  switch (area) {
    case 'manage': return ok({ items: games.filter(g => inPeriod(g.conditions)) });
    case 'tasks': return ok(tasks(games));
    case 'publications': {
      const items = publications.filter(p => p.teamId === teamId);
      if (!write) return ok({ items });
      const record = items.find(p => p.publicationId === key)!;
      record.delivery.lastSuccessAt = now();
      return ok(record);
    }
    case 'settings':
      if (input.disconnect) teams.splice(teams.indexOf(north), 1);
      else if (write) {
        const { expectedVersion, ...changes } = input;
        Object.assign(settings, changes, { version: expectedVersion + 1 });
        north.timeZone = settings.timeZone;
      }
      return ok(settings);
    case 'templates': {
      if (!write) return ok({ items: templates, history: history() });
      const { expectedVersion, ...fields } = input;
      const item = { ...fields, key: decodeURIComponent(key), version: expectedVersion + 1 };
      const index = templates.findIndex(t => t.key === item.key);
      if (index < 0) templates.push(item);
      else templates[index] = item;
      return ok(item);
    }
    case 'members':
      if (!write) return ok({ items: members });
      if (key) return ok(changeRole(key, input.role));
      return ok({ items: (input.changes as Schema['CaptainChanges']['changes']).map(c => changeRole(c.memberId, c.role)) });
    case 'catalog': {
      const favorites = history();
      const items = catalog.filter(({ conditions: c }) => inPeriod(c) &&
        (!query.has('city') || ['санкт-петербург', 'спб'].includes(query.get('city')!.toLowerCase())) &&
        (!query.has('format') || query.get('format') === c.format) &&
        (!query.has('league') || query.get('league') === c.league));
      for (const event of items) {
        const { organizer, league, series } = event.conditions;
        event.favorite = settings.favoriteOrganizers.includes(organizer!) || settings.favoriteLeagues.includes(league!)
          || favorites.some(f => f.organizer === organizer && f.series === series);
      }
      return ok({ items, sources: [] });
    }
    case 'schedule': {
      const drafts: Schema['DraftVersion'][] = input.drafts;
      const selected = batch(drafts.map(d => d.gameId));
      if (selected.length !== drafts.length || selected.some(({ game }) => game.status !== 'DRAFT' ||
        !drafts.some(d => d.gameId === game.gameId && d.expectedVersion === game.version))) return conflict('VERSION_CONFLICT');
      if (key === 'preview') {
        const preview = structuredClone(selected);
        for (const m of preview) refresh(m, true);
        return ok({ ...message(preview), scope: 'SELECTED_DRAFTS', teamId, teamName: north.teamName,
          asOf: now(), previewVersion: id(), compact: false, warnings: [] } satisfies Schema['Preview']);
      }
      for (const m of selected) {
        m.game.status = 'PUBLISHED';
        m.game.version++;
        refresh(m);
      }
      const record = publication(selected, 51 + publications.length);
      published.push(...selected);
      publications.unshift(record);
      return ok(record);
    }
    case 'games': {
      const past = archive.find(d => d.game.teamId === teamId && d.game.gameId === key);
      if (past) {
        if (action !== 'result') return ok(past);
        const { expectedVersion, ...fields } = input as Schema['SaveResult'];
        past.game.result = { ...fields, version: expectedVersion + 1, updatedAt: now() };
        return ok(past.game.result);
      }
      const match = key ? matches.find(m => m.game.teamId === teamId && m.game.gameId === key) : createDraft(input);
      if (!match) break;
      const { game, lineup, management } = match;
      if (action === 'registrations') {
        const self = target === 'me';
        const add = method === 'DELETE' ? undefined : self ? { memberId: teams.find(t => t.teamId === teamId)!.memberId } : input;
        return ok(register(match, add, self ? undefined : target, !self));
      }
      if (action === 'reminders') return ok({ acceptedAt: now() });
      if (action === 'seat-offers') {
        if (!write) return ok({ items: match.offers });
        const offer = match.offers.find(o => o.offerId === target)!;
        return ok({ ...register(match, undefined, offer.registrationId, true), message: 'Приглашение закрыто' });
      }
      if (action === 'cancel') return ok(cancel(match, input.reason));
      if (action === 'booking') {
        game.bookingStatus = input.status;
        game.confirmedSeats = input.confirmedSeats;
        management.prebooked = false;
        management.bookingUpdatedAt = now();
        management.bookingUpdatedBy = north;
        game.version++;
        allocate(match);
      } else if (method === 'PATCH') {
        if (input.fields.capacity < lineup.main.length) return conflict('CAPACITY_BELOW_ROSTER');
        if (input.fields.waitlistEnabled === false && lineup.waitlist.length) return conflict('WAITLIST_NOT_EMPTY');
        edit(match, input.fields);
        allocate(match);
      }
      refresh(match);
      return ok({ game, lineup, snapshot: null, management: game.actions.canManage ? management : null });
    }
  }
  return Response.json({ code: 'NOT_FOUND' }, { status: 404 });
}

// Installed only in the prototype entry point. No fallback to a network request.
export function demoFetch(onChange: () => void): typeof fetch {
  return async (url, init) => {
    init?.signal?.throwIfAborted();
    const method = init?.method ?? 'GET';
    const response = handle(new URL(String(url), 'https://demo.invalid'), method, String(init?.body ?? ''));
    if (response.ok && method !== 'GET') onChange();
    return response;
  };
}
