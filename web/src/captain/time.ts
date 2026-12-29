// The browser and the team need not share a time zone. Keep calendar arithmetic in UTC.
export function localTime(instant: string | number, timeZone: string) {
  return new Date(instant).toLocaleString('sv-SE', {
    timeZone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
  }).replace(' ', 'T');
}

export function toInstant(wallTime: string, zone: string) {
  if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d$/.test(wallTime)) return null;
  const target = Date.parse(wallTime + 'Z');
  if (!Number.isFinite(target)) return null;
  let time = target;
  for (let i = 0; i < 3; i++) {
    const local = localTime(time, zone);
    if (local === wallTime) return new Date(time).toISOString();
    time += target - Date.parse(local + 'Z');
  }
  return null; // Nonexistent local time during a clock change.
}

// Keep partial input editable. Only complete dates are converted to the internal ISO order.
export function displayValue(value: string) {
  return value.replace(/^(\d{4})-(\d\d)-(\d\d)(?:T(\d\d:\d\d))?$/, (_, year, month, day, time) =>
    [day, month, year].join('.') + (time ? ' ' + time : ''));
}

export function inputValue(text: string) {
  return text.replace(/^(\d\d)\.(\d\d)\.(\d{4})(?: (\d\d:\d\d))?$/, (_, day, month, year, time) =>
    [year, month, day].join('-') + (time ? 'T' + time : ''));
}

export function isDay(value: string) {
  return /^\d{4}-\d\d-\d\d$/.test(value) && Number.isFinite(Date.parse(value)) &&
    new Date(value).toISOString().slice(0, 10) === value;
}

export function isTime(value: string) {
  return /^([01]\d|2[0-3]):[0-5]\d$/.test(value);
}

export function calendarMonth(month: string) {
  const first = new Date(month + '-01');
  const shift = (delta: number) => new Date(Date.UTC(first.getUTCFullYear(), first.getUTCMonth() + delta, 1));
  const next = shift(1);
  return {
    column: first.getUTCDay() || 7,
    count: new Date(next.getTime() - 86400000).getUTCDate(),
    previous: shift(-1).toISOString().slice(0, 7),
    next: next.toISOString().slice(0, 7),
  };
}

export function schedulePeriod(today: string, zone: string) {
  const days = Array.from({ length: 15 }, (_, i) =>
    new Date(Date.parse(today) + i * 86400000).toISOString().slice(0, 10));
  const weeks: string[][] = [];
  for (const day of days.slice(0, 14)) {
    if (!weeks.length || new Date(day).getUTCDay() === 1) weeks.push([]);
    weeks.at(-1)!.push(day);
  }
  return {
    weeks,
    from: toInstant(today + 'T00:00', zone)!,
    to: toInstant(days[14] + 'T00:00', zone)!,
  };
}

export function shortDate(day: string) {
  return new Date(day).toLocaleDateString('ru-RU', { timeZone: 'UTC', day: 'numeric', month: 'short' });
}

export function when(instant: string, timeZone: string) {
  return new Date(instant).toLocaleString('ru-RU', {
    timeZone, day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
  });
}
