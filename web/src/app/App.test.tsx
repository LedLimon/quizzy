import { fireEvent, render, screen, within } from '@testing-library/react';
import { expect, test, vi } from 'vitest';
import { App } from './App';
import type { LoadGames } from './App';

test('the empty personal view opens the full schedule and focuses its navigation button', async () => {
  const loadGames = vi.fn<LoadGames>().mockResolvedValue([]);
  render(<App loadGames={loadGames} />);

  fireEvent.click(await screen.findByRole('button', { name: 'Посмотреть все игры' }));

  const nav = screen.getByRole('navigation', { name: 'Разделы' });
  const all = within(nav).getByRole('button', { name: 'Все игры' });
  expect(all).toHaveAttribute('aria-current', 'page');
  expect(all).toHaveFocus();
  expect(await screen.findByText('Пока нет доступных игр')).toBeInTheDocument();
  expect(loadGames).toHaveBeenLastCalledWith('all', expect.any(AbortSignal));
});

test('leaving a loading tab aborts its request', async () => {
  const loadGames = vi.fn<LoadGames>((tab, signal) => {
    if (tab === 'all') return Promise.resolve([]);
    return new Promise((_, reject) => {
      signal.addEventListener('abort', () => reject(signal.reason), { once: true });
    });
  });
  render(<App loadGames={loadGames} />);
  expect(screen.getByRole('status')).toHaveTextContent('Загружаем игры');

  const [, signal] = loadGames.mock.calls[0];
  fireEvent.click(screen.getByRole('button', { name: /^Все игры$/ }));

  expect(signal.aborted).toBe(true);
  expect(await screen.findByText('Пока нет доступных игр')).toBeInTheDocument();
  expect(screen.queryByRole('alert')).not.toBeInTheDocument();
});
