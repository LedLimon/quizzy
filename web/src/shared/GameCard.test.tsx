import { render, screen } from '@testing-library/react';
import { expect, test } from 'vitest';
import type { Schema } from '../api/client';
import example from '../../../contracts/examples/game.json';
import { GameCard } from './GameCard';
import { ArchiveCard } from './ArchiveCard';
import club60 from './organizers/club60.svg';
import bulb from './quiz-bulb.svg';
import microphone from './quiz-microphone.svg';

function card() {
  return structuredClone(example) as Schema['GameDetail'];
}

test('uses the same organizer or chosen illustration on tickets and archived games', () => {
  const { game } = card();
  game.conditions.organizer = '60 секунд';
  const { container, rerender } = render(<GameCard game={game} />);
  const image = () => container.querySelector('img');
  expect(image()).toHaveAttribute('src', club60);
  game.conditions.icon = 'microphone';
  rerender(<GameCard game={game} featured />);
  expect(image()).toHaveAttribute('src', microphone);
  rerender(<ArchiveCard game={game} personal />);
  expect(image()).toHaveAttribute('src', microphone);
  game.conditions.icon = null;
  game.conditions.organizer = null;
  rerender(<GameCard game={game} />);
  expect(image()).toHaveAttribute('src', bulb);
});

test('shows corrected terms and the current per-person estimate independently of the source', () => {
  const detail = card();
  const { game } = detail;
  game.conditions.price.amountKopecks = 240000;
  game.estimate = { gamePerPersonKopecks: 40000, minimumPerPersonKopecks: 90000 };
  const { rerender } = render(<GameCard game={game} details={detail} />);
  expect(screen.getByText('2 400 ₽ за команду', { exact: false })).toHaveTextContent('Минимальный заказ 500 ₽ с человека');
  expect(screen.getByText(/Ориентировочно/)).toHaveTextContent('400 ₽ за игру, минимум 900 ₽ за вечер');
  expect(screen.getByText('Исходный текст о цене').closest('details')).toHaveTextContent('2 100 ₽ с команды');

  game.conditions.price.amountKopecks = 210000;
  game.roster.mainCount = 4;
  game.estimate = { gamePerPersonKopecks: 52500, minimumPerPersonKopecks: 102500 };
  rerender(<GameCard game={game} />);
  expect(screen.getByText(/Ориентировочно/)).toHaveTextContent('525 ₽ за игру, минимум 1 025 ₽ за вечер');
  game.roster.mainCount = 6;
  game.estimate = { gamePerPersonKopecks: 35000, minimumPerPersonKopecks: 85000 };
  rerender(<GameCard game={game} />);
  expect(screen.getByText(/Ориентировочно/)).toHaveTextContent('350 ₽ за игру, минимум 850 ₽ за вечер');
  game.roster.mainCount = 0;
  rerender(<GameCard game={game} />);
  expect(screen.queryByText(/Ориентировочно/)).toBeNull();
});

test('distinguishes zero from absent prices without inventing a minimum', () => {
  const { game } = card();
  game.conditions.price = { unit: 'FREE', amountKopecks: 0, extra: null, sourceText: 'Старая цена' };
  game.estimate = { gamePerPersonKopecks: 0, minimumPerPersonKopecks: null };
  const { rerender } = render(<GameCard game={game} />);
  expect(screen.getByText('Бесплатно')).toBeVisible();
  expect(screen.getByText(/Ориентировочно/)).toHaveTextContent(/0 ₽ за игру$/);
  game.conditions.price = { ...game.conditions.price, unit: 'UNKNOWN', amountKopecks: null };
  game.estimate = { gamePerPersonKopecks: null, minimumPerPersonKopecks: null };
  rerender(<GameCard game={game} />);
  expect(screen.getByText('Цена уточняется')).toBeVisible();
  expect(screen.queryByText(/Ориентировочно|Старая цена/)).toBeNull();
});

test('includes the venue city once, labels the organizer host and omits invalid links', () => {
  const detail = card();
  const { game } = detail;
  const full = game.conditions.address!;
  game.city = 'Санкт-Петербург';
  game.conditions.address = 'улица Примерная, 1';
  const route = () => new URL(screen.getByRole<HTMLAnchorElement>('link', { name: 'Маршрут' }).href);
  const { rerender } = render(<GameCard game={game} details={detail} />);
  expect(route().searchParams.get('rtext')).toBe('~' + full);
  expect(screen.getByRole('link', { name: /Страница организатора · example\.org/ })).toHaveAttribute('href', game.conditions.organizerUrl);
  game.conditions.address = full;
  rerender(<GameCard game={game} details={detail} />);
  expect(route().searchParams.get('rtext')).toBe('~' + full);
  game.conditions.format = 'ONLINE';
  game.conditions.organizerUrl = 'https://example.org@somewhere.invalid';
  rerender(<GameCard game={game} details={detail} />);
  expect(screen.queryByRole('link')).toBeNull();
});
