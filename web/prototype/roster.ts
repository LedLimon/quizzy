import type { Schema } from '../src/api/client';
import { id, members, now, teams, type Match } from './model';
import { localTime } from '../src/captain/time';

const hour = 3600000;
const until = (m: Match) => Date.parse(m.game.conditions.startsAt) - Date.now();
const member = (m: Match) => teams.find(t => t.teamId === m.game.teamId)!;
const inviters = new Map<string, string>();

function share(p: Schema['Price'] | Schema['Extra'], count: number) {
  if (p.unit === 'UNKNOWN' || p.amountKopecks === null) return null;
  return p.unit === 'PER_TEAM' ? Math.ceil(p.amountKopecks / count) : p.amountKopecks;
}

export function refresh(m: Match, preview = false) {
  const { game: g, lineup: { main, waitlist }, management } = m;
  const team = member(m);
  const own = (player: Schema['Participant']) => player.memberId === team.memberId;
  const player = main.find(own);
  const i = waitlist.findIndex(own);
  const active = g.status === 'PUBLISHED' && until(m) > 0;
  const canLeave = active && (player ? until(m) > hour : i >= 0);
  const canManage = team.canManageTeam || (g.status === 'PUBLISHED' && team.memberId === g.captain?.memberId);
  const capacity = g.bookingStatus === 'CONFIRMED' ? Math.min(management.capacity, g.confirmedSeats ?? Infinity) : management.capacity;
  const open = (active || preview) && g.bookingStatus !== 'DECLINED';
  const availableSeats = open ? Math.max(0, capacity - main.length - waitlist.length) : 0;
  const canWaitlist = open && !availableSeats && g.waitlistEnabled;
  g.myRegistration = player ? { registrationId: player.registrationId, status: 'MAIN', position: null }
    : i >= 0 ? { registrationId: waitlist[i].registrationId, status: 'WAITLIST', position: i + 1 } : null;
  g.roster = { mainCount: main.length, capacity, waitingCount: waitlist.length, availableSeats, canWaitlist };
  g.actions = {
    canManage, canCancel: canManage && g.status === 'PUBLISHED', canLeave,
    canRemind: canManage && active && g.bookingStatus !== 'DECLINED',
    canJoin: active && !g.myRegistration && (availableSeats > 0 || canWaitlist),
    warnBeforeLeave: canLeave && !!player && g.bookingStatus === 'CONFIRMED',
  };
  g.bookingAtRisk = g.bookingStatus === 'NOT_REQUESTED' && !!management.bookingDeadlineAt &&
    Date.parse(management.bookingDeadlineAt) <= Date.now();
  const price = g.conditions.price;
  g.estimate = null;
  if (main.length) {
    const base = share(price, main.length);
    const extra = price.extra?.kind === 'MIN_ORDER' ? share(price.extra, main.length) : null;
    g.estimate = { gamePerPersonKopecks: base,
      minimumPerPersonKopecks: base !== null && extra !== null ? base + extra : null };
  }
}

// A pending invitation holds one seat but the player stays in the queue until they answer.
export function allocate(m: Match) {
  refresh(m);
  const { game: g, lineup: { main, waitlist } } = m;
  m.offers = m.offers.filter(o => waitlist.some(p => p.registrationId === o.registrationId));
  g.rosterVersion++;
  if (g.status !== 'PUBLISHED' || g.bookingStatus === 'DECLINED' || until(m) <= 0) return;
  let free = g.roster.capacity - main.length - m.offers.length;
  for (const person of [...waitlist]) {
    if (free <= 0) break;
    if (m.offers.some(o => o.registrationId === person.registrationId)) continue;
    free--;
    if (until(m) >= 24 * hour) {
      main.push(person);
      waitlist.splice(waitlist.indexOf(person), 1);
    } else {
      const inviter = members.find(p => p.memberId === inviters.get(person.registrationId));
      const responsibleId = person.memberId ?? inviter?.memberId ?? g.captain?.memberId ?? null;
      const canRespond = responsibleId === member(m).memberId;
      m.offers.push({ registrationId: person.registrationId, offerId: id(), offeredAt: now(),
        guestName: person.memberId ? null : person.displayName, responsibleId,
        responsibleName: person.memberId ? person.displayName : inviter?.displayName ?? g.captain?.displayName ?? null,
        canRespond, canAccept: canRespond, canPass: g.actions.canManage });
    }
  }
  refresh(m);
}

export function answer(m: Match, offer: Schema['SeatOffer'], accept: boolean) {
  const { waitlist, main } = m.lineup;
  const index = waitlist.findIndex(p => p.registrationId === offer.registrationId);
  if (index < 0 || !offer.canRespond || until(m) <= 0) return 'Приглашение закрыто';
  if (accept && (m.game.bookingStatus === 'DECLINED' || main.length >= m.game.roster.capacity)) return 'Мест нет';
  const [player] = waitlist.splice(index, 1);
  if (accept) main.push(player);
  allocate(m);
  return accept ? 'Место подтверждено' : 'Приглашение отклонено';
}

export function register(m: Match, add?: Schema['AddRegistration'], removeId?: string, manual = false) {
  const { game: g, lineup: { main, waitlist } } = m;
  const team = member(m);
  const target = add && 'guestName' in add ? { displayName: add.guestName, memberId: null }
    : add && manual ? members.find(p => p.memberId === add.memberId)! : team;
  const previous = [...main, ...waitlist].find(p => removeId ? p.registrationId === removeId
    : p.memberId && p.memberId === target.memberId);
  let message: string;
  let registration: Schema['Registration'];
  if (add) {
    const person = previous ?? { displayName: target.displayName, memberId: target.memberId, registrationId: id() };
    if (!previous) {
      if ('invitedBy' in add && add.invitedBy) inviters.set(person.registrationId, add.invitedBy);
      if (!g.roster.availableSeats && !g.roster.canWaitlist) return { message: 'Запись закрыта' };
      (g.roster.canWaitlist ? waitlist : main).push(person);
    }
    const position = waitlist.indexOf(person) + 1;
    registration = position ? { registrationId: person.registrationId, status: 'WAITLIST', position }
      : { registrationId: person.registrationId, status: 'MAIN', position: null };
    message = position ? (manual ? 'В резерве №' : previous ? 'Ты уже в резерве №' : 'Места закончились. Ты в резерве №') + position
      : manual ? 'В составе' : previous ? 'Ты уже в составе' : 'Ты в составе, место ' + main.length + ' из ' + g.roster.capacity;
  } else {
    if (!previous) return { message: 'Тебя нет в списке этой игры' };
    if (!manual && !g.actions.canLeave) return { message: 'До игры час или меньше. Чтобы выписаться, напиши капитану' };
    registration = { registrationId: previous.registrationId, status: 'LEFT', position: null };
    message = manual ? 'Запись снята' : 'Ты выписался';
    const list = main.includes(previous) ? main : waitlist;
    list.splice(list.indexOf(previous), 1);
  }
  const waiting = waitlist.length;
  const offered = m.offers.length;
  allocate(m);
  if (!add && waitlist.length < waiting) message += '. Место перешло первому из резерва';
  if (!add && m.offers.length > offered) message += '. Место предложено следующему в резерве';
  return { teamId: g.teamId, gameId: g.gameId, registration, roster: g.roster, rosterVersion: g.rosterVersion,
    bookingStatus: g.bookingStatus, message };
}

export function chatAction(m: Match, join: boolean) {
  const { game: g } = m;
  if (until(m) <= 0) return 'Запись закрыта';
  const result = register(m, join ? { memberId: member(m).memberId } : undefined);
  const day = localTime(g.conditions.startsAt, g.timeZone).slice(5, 10).split('-').reverse().join('.');
  return result.message.replace('Ты в составе,', 'Ты в составе на ' + day + ',');
}
