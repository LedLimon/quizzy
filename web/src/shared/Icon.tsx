const paths = {
  down: 'M5 9l7 7 7-7',
  refresh: 'M20 5v6h-6M4 19v-6h6M5 8a8 8 0 0 1 14-1l1 4M4 13l1 4a8 8 0 0 0 14-1',
  message: 'M4 4h16v13H9l-5 4ZM8 9h8M8 13h5',
  bell: 'M18 9a6 6 0 1 0-12 0c0 6-3 6-3 8h18c0-2-3-2-3-8M10 20q2 3 4 0',
  decline: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0M6 6l12 12',
  settings: 'M10 2h4l.6 2.5 2 .9 2.3-1.3 2 3.5-1.8 1.8.3 2.1 2.3 1.1-.7 3.9-2.6.2-1.4 1.6.6 2.5-3.8 1.4-1.5-2.1h-.6l-1.5 2.1-3.8-1.4.6-2.5-1.4-1.6-2.6-.2-.7-3.9 2.3-1.1.3-2.1-1.8-1.8 2-3.5 2.3 1.3 2-.9ZM15.5 12a3.5 3.5 0 1 1-7 0 3.5 3.5 0 1 1 7 0',
  people: 'M15 20v-1a6 5 0 0 0-12 0v1M12 7a3 3 0 1 1-6 0 3 3 0 1 1 6 0M16 4a3 3 0 0 1 0 6M17 14q4 1 4 6',
  logout: 'M10 4H4v16h6M9 12h12m-5-5 5 5-5 5',
  filter: 'M3 5h18M6 12h12M9 19h6',
  calendar: 'M6 5h12a3 3 0 0 1 3 3v10a3 3 0 0 1-3 3H6a3 3 0 0 1-3-3V8a3 3 0 0 1 3-3ZM7 3v4m10-4v4M3 10h18m-12.5 5 2.4 2.3L15.5 13',
  grid: 'M5 3h4q1 0 1 1v5q0 1-1 1H4q-1 0-1-1V5q0-2 2-2ZM15 3h4q2 0 2 2v4q0 1-1 1h-5q-1 0-1-1V4q0-1 1-1ZM4 14h5q1 0 1 1v5q0 1-1 1H5q-2 0-2-2v-4q0-1 1-1Zm11 0h5q1 0 1 1v4q0 2-2 2h-4q-1 0-1-1v-5q0-1 1-1Z',
  map: 'M20 10c0 5.5-8 12-8 12S4 15.5 4 10a8 8 0 1 1 16 0ZM15 10a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z',
  ticket: 'M3 5h18v5a2 2 0 0 0 0 4v5H3v-5a2 2 0 0 0 0-4ZM15 5v2m0 4v2m0 4v2',
  clock: 'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 7v5l3 2',
  check: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M7 12l3.3 3.4L17 9',
  star: 'm12 2 2.5 7.5L22 12l-7.5 2.5L12 22l-2.5-7.5L2 12l7.5-2.5Z',
  alert: 'M12 8v5m0 3v.2M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 0 1 19 0',
};

export function Icon({ name, size = 18 }: { name: keyof typeof paths; size?: number }) {
  return (
    <svg aria-hidden="true" width={size} height={size} viewBox="0 0 24 24"
      fill="none" stroke="currentColor" strokeWidth="1.85" strokeLinecap="round" strokeLinejoin="round">
      <path d={paths[name]} />
    </svg>
  );
}
