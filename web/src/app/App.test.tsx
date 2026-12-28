import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { expect, test, vi } from 'vitest';
import { createClient } from '../api/client';
import { Schedule } from './Schedule';
import me from '../../../contracts/examples/me.json';

function renderSchedule(transport: typeof fetch) {
  const session = {
    api: createClient('test', transport),
    telegram: { ready() {}, initData: 'test' },
    expiresAt: Date.now() + 60000,
  };
  render(<Schedule session={session} expire={vi.fn()} logout={vi.fn()} />);
}

test('the empty personal view opens the full schedule and focuses its navigation button', async () => {
  const transport = vi.fn<typeof fetch>(async url =>
    Response.json(url === '/api/v1/me' ? me : { items: [], nextCursor: null }));
  renderSchedule(transport);

  fireEvent.click(await screen.findByRole('button', { name: 'Посмотреть все игры' }));

  const nav = screen.getByRole('navigation', { name: 'Разделы' });
  const all = within(nav).getByRole('button', { name: 'Все игры' });
  expect(all).toHaveAttribute('aria-current', 'page');
  expect(all).toHaveFocus();
  expect(await screen.findByText('Пока нет доступных игр')).toBeInTheDocument();
  expect(transport).toHaveBeenLastCalledWith('/api/v1/games?teamId=' + me.suggestedTeamId, expect.anything());
});

test('leaving a loading tab aborts its request', async () => {
  const transport = vi.fn<typeof fetch>(async (url, options) => {
    if (url === '/api/v1/me') return Response.json(me);
    if (url !== '/api/v1/me/games') return Response.json({ items: [], nextCursor: null });
    const signal = options!.signal!;
    return new Promise((_, reject) => {
      signal.addEventListener('abort', () => reject(signal.reason), { once: true });
    });
  });
  renderSchedule(transport);
  await screen.findByText('Загружаем игры…');
  await waitFor(() => expect(transport).toHaveBeenCalledWith('/api/v1/me/games', expect.anything()));
  const signal = transport.mock.calls.find(([url]) => url === '/api/v1/me/games')![1]!.signal!;
  fireEvent.click(screen.getByRole('button', { name: /^Все игры$/ }));

  expect(signal.aborted).toBe(true);
  expect(await screen.findByText('Пока нет доступных игр')).toBeInTheDocument();
  expect(screen.queryByRole('alert')).not.toBeInTheDocument();
});
