// The browser and the team need not share a time zone. Keep calendar arithmetic in UTC.
export function localTime(instant: string | number, timeZone: string) {
  return new Date(instant).toLocaleString('sv-SE', {
    timeZone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  }).replace(' ', 'T');
}

export function toInstant(wallTime: string, zone: string) {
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
    timeZone, day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit',
  });
}
