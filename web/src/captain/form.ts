import type { Schema } from '../api/client';
import { isTime, localTime, toInstant } from './time';

export type EditorData = {
  team: Schema['Membership'];
  defaults: Pick<Schema['Defaults'], 'minToBook' | 'capacity' | 'waitlistEnabled' | 'reminders' | 'deadlineMinutesBeforeStart'>;
  members: Schema['Member'][];
  templates: Schema['Template'][];
  city?: string;
  history?: Schema['SeriesGame'][];
  venues?: Schema['TeamVenue'][];
  detail?: Schema['GameDetail'];
};

export const emptyDraftBooking = { bookingConfirmed: false, confirmedSeats: '', acceptBelowMinimum: false };
export type DraftBookingForm = typeof emptyDraftBooking;

export function readDraftBooking(form: DraftBookingForm, minToBook?: number,
  previous?: Pick<Schema['Game'], 'confirmedSeats' | 'minToBook'>) {
  const fields: Pick<Schema['GameFields'], 'bookingStatus' | 'confirmedSeats' | 'acceptBelowMinimum'> = {
    bookingStatus: form.bookingConfirmed ? 'CONFIRMED' : 'NOT_REQUESTED', confirmedSeats: null,
  };
  const errors: Errors = {};
  const value = form.confirmedSeats.trim();
  let showAcceptance = false;
  if (form.bookingConfirmed && value) {
    const seats = Number(value);
    if (!/^\d+$/.test(value) || seats < 1 || seats > 2147483647) {
      errors.confirmedSeats = 'Укажите целое число мест от 1 до 2147483647 или оставьте поле пустым';
    } else {
      fields.confirmedSeats = seats;
      // The catalog API chooses the matching template and the final minimum on import.
      showAcceptance = minToBook === undefined || seats < minToBook &&
        (seats !== previous?.confirmedSeats || minToBook !== previous.minToBook);
      if (showAcceptance && form.acceptBelowMinimum) fields.acceptBelowMinimum = true;
      if (showAcceptance && minToBook !== undefined && !form.acceptBelowMinimum) {
        errors.acceptBelowMinimum = 'Подтвердите меньший состав или измените минимум';
      }
    }
  }
  return { fields, errors, showAcceptance };
}

function rubles(value?: number | null) {
  return value == null ? '' : String(value / 100);
}

export function initialForm({ team, defaults, detail, members }: EditorData, template?: Schema['Template'], previous?: Schema['SeriesGame']) {
  const d = previous?.defaults ?? template?.defaults ?? defaults;
  const game = detail?.game;
  const c = game?.conditions;
  const m = detail?.management;
  const reminders = m?.reminders ?? d.reminders;
  const price = c?.price ?? previous?.price;
  const captain = previous?.captainId && members.some(m => m.memberId === previous.captainId) ? previous.captainId : team.memberId;
  const extra = price?.extra;
  const local = (time?: string | null) => time ? localTime(time, team.timeZone) : '';
  const bookingConfirmed = game?.status === 'DRAFT' && game.bookingStatus === 'CONFIRMED';
  return {
    ...emptyDraftBooking, bookingConfirmed, confirmedSeats: bookingConfirmed ? String(game.confirmedSeats ?? '') : '',
    templateKey: template?.key ?? '', title: c?.title ?? previous?.title ?? '',
    icon: c?.icon ?? previous?.icon ?? null,
    organizer: c?.organizer ?? previous?.organizer ?? template?.organizer ?? '', series: c?.series ?? previous?.series ?? template?.series ?? '',
    league: c?.league ?? previous?.league ?? template?.league ?? '', number: c?.number ?? '', season: c?.season ?? previous?.season ?? '',
    day: '', clock: previous?.startTime ?? '',
    startsAt: local(c?.startsAt), endsAt: local(c?.endsAt), bookingDeadlineAt: local(m?.bookingDeadlineAt),
    format: c?.format ?? 'OFFLINE', venue: c?.venue ?? previous?.venue.name ?? '', address: c?.address ?? previous?.venue.address ?? '',
    instructions: c?.instructions ?? '', organizerUrl: c?.organizerUrl ?? '',
    unit: price?.unit ?? 'UNKNOWN', amount: rubles(price?.amountKopecks), sourceText: price?.sourceText ?? '',
    kind: extra?.kind ?? '' as const, extraUnit: extra?.unit ?? 'PER_PERSON',
    extraAmount: rubles(extra?.amountKopecks), description: extra?.description ?? '',
    minToBook: String(game?.minToBook ?? d.minToBook), capacity: String(m?.capacity ?? d.capacity),
    organizerLimit: String(c?.organizerLimit ?? previous?.organizerLimit ?? ''), limitCorrectionReason: '',
    captainId: game ? game.captain?.memberId ?? '' : template?.captainId ?? captain,
    showPrice: previous?.defaults.showPrice, showAddress: previous?.defaults.showAddress,
    joinCreator: false, clearInactiveCreator: false, waitlistEnabled: game?.waitlistEnabled ?? d.waitlistEnabled,
    localTime: reminders.localTime ?? '', dayBefore: reminders.dayBefore,
    twoHoursBefore: reminders.twoHoursBefore, note: game?.note ?? '',
  };
}

export type Form = ReturnType<typeof initialForm>;
export type Errors = Record<string, string>;

export function domain(url: string) {
  if (!url.startsWith('https://')) return;
  try {
    const link = new URL(url);
    if (!link.username && !link.password) return link.hostname;
  } catch { return; }
}

export function readForm(f: Form, data: EditorData) {
  const { team, detail, members } = data;
  const errors: Errors = {};
  const old = detail?.game.conditions;
  const text = (value: string) => value.trim() || null;
  function money(value: string, key: string) {
    const amount = Math.round(Number(value.replace(',', '.')) * 100);
    if (!/^\d+([.,]\d{1,2})?$/.test(value) || !Number.isSafeInteger(amount)) {
      errors[key] = 'Укажите сумму в рублях, до двух знаков после запятой';
    }
    return amount;
  }

  if (!text(f.title)) errors.title = 'Введите название';
  if (f.localTime && !isTime(f.localTime)) errors.localTime = 'Укажите время от 00:00 до 23:59';
  const instant = (value: string, previous?: string | null) =>
    previous && value === localTime(previous, team.timeZone) ? previous : toInstant(value, team.timeZone);
  const startsAt = instant(f.startsAt, old?.startsAt);
  const endsAt = instant(f.endsAt, old?.endsAt);
  const bookingDeadlineAt = instant(f.bookingDeadlineAt, detail?.management?.bookingDeadlineAt);
  if (!startsAt || Date.parse(startsAt) <= Date.now()) errors.startsAt = 'Укажите будущие дату и время';
  if (f.endsAt && (!endsAt || (startsAt && Date.parse(endsAt) <= Date.parse(startsAt)))) {
    errors.endsAt = 'Окончание должно быть позже начала';
  }
  if (f.bookingDeadlineAt && (!bookingDeadlineAt || (startsAt && Date.parse(bookingDeadlineAt) >= Date.parse(startsAt)))) {
    errors.bookingDeadlineAt = 'Срок подачи заявки должен быть раньше начала';
  }
  const offline = f.format === 'OFFLINE';
  if (f.format === 'UNKNOWN') errors.format = 'Выберите формат';
  if (offline && !text(f.venue)) errors.venue = 'Укажите площадку';
  if (offline && !text(f.address)) errors.address = 'Укажите адрес';
  if (f.format === 'ONLINE' && !text(f.instructions)) errors.instructions = 'Укажите, как подключиться';
  if (text(f.organizerUrl) && !domain(f.organizerUrl.trim())) errors.organizerUrl = 'Нужна ссылка HTTPS без логина и пароля';
  if (!members.some(m => m.memberId === f.captainId)) errors.captainId = 'Выберите действующего участника';

  const minToBook = Number(f.minToBook);
  const capacity = Number(f.capacity);
  const booking = readDraftBooking(f, minToBook, detail?.game);
  const organizerLimit = f.organizerLimit ? Number(f.organizerLimit) : null;
  const validCount = (n: number) => Number.isSafeInteger(n) && n >= 1;
  if (!validCount(minToBook)) errors.minToBook = 'Минимум — целое число от 1';
  if (!validCount(capacity) || capacity < minToBook) errors.capacity = 'Лимит должен быть целым и не меньше минимума';
  if (organizerLimit !== null && !validCount(organizerLimit)) errors.organizerLimit = 'Нужно целое число от 1';
  if (organizerLimit && capacity > organizerLimit) errors.capacity = 'Превышен лимит организатора';
  if (detail && capacity < detail.game.roster.mainCount) errors.capacity = 'Лимит меньше текущего состава';
  if (detail?.game.roster.waitingCount && !f.waitlistEnabled) errors.waitlistEnabled = 'В резерве есть игроки';
  const correction = old?.organizerLimit != null && organizerLimit !== old.organizerLimit;
  if (correction && !text(f.limitCorrectionReason)) errors.limitCorrectionReason = 'Объясните изменение лимита';
  const editableBooking = detail ? detail.game.status === 'DRAFT' : f.bookingConfirmed;
  if (editableBooking) Object.assign(errors, booking.errors);

  const price: Schema['Price'] = {
    unit: f.unit, sourceText: text(f.sourceText),
    amountKopecks: f.unit === 'UNKNOWN' ? null : f.unit === 'FREE' ? 0 : money(f.amount, 'amount'),
    extra: f.kind ? {
      kind: f.kind, unit: f.extraUnit, description: f.description.trim(),
      amountKopecks: f.extraAmount ? money(f.extraAmount, 'extraAmount') : null,
    } : null,
  };
  if (price.extra && !price.extra.description) errors.description = 'Поясните доплату';
  const fields: Schema['GameFields'] = {
    title: f.title.trim(), icon: f.icon, organizer: text(f.organizer), series: text(f.series), league: text(f.league),
    number: text(f.number), season: text(f.season), startsAt: startsAt ?? undefined, endsAt,
    format: f.format === 'UNKNOWN' ? undefined : f.format,
    venue: f.format === 'ONLINE' ? null : text(f.venue), address: f.format === 'ONLINE' ? null : text(f.address),
    instructions: offline ? null : text(f.instructions),
    organizerUrl: text(f.organizerUrl), price, captainId: f.captainId, minToBook, capacity, organizerLimit,
    ...(editableBooking && booking.fields),
    ...(correction && { limitCorrectionReason: f.limitCorrectionReason.trim() }),
    bookingDeadlineAt, waitlistEnabled: f.waitlistEnabled, note: text(f.note),
    ...(f.showPrice !== undefined && { showPrice: f.showPrice, showAddress: f.showAddress }),
    reminders: { localTime: text(f.localTime), dayBefore: f.dayBefore, twoHoursBefore: f.twoHoursBefore },
  };
  return { fields, errors };
}

export function changedFields(fields: Schema['GameFields'], initial: Schema['GameFields']): Schema['GameFields'] {
  return Object.fromEntries(Object.entries(fields).filter(([key, value]) =>
    JSON.stringify(value) !== JSON.stringify(initial[key as keyof typeof initial])));
}

export function priceText(price: Schema['Price']) {
  const amount = (kopecks: number | null, unit: string) => {
    if (unit === 'FREE') return 'Бесплатно';
    if (kopecks === null) return 'Уточняется';
    return (kopecks / 100).toLocaleString('ru-RU') + ' ₽' +
      (unit === 'PER_TEAM' ? ' за команду' : unit === 'PER_PERSON' ? ' с человека' : '');
  };
  const { extra } = price;
  return [amount(price.amountKopecks, price.unit),
    extra && extra.description + ' · ' + amount(extra.amountKopecks, extra.unit)]
    .filter(Boolean).join(' · ');
}
