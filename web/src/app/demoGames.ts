import type { LoadGames } from './App';
import type { Game } from '../shared/GameCard';

const games: readonly Game[] = [
  {
    id: 'visual-quiz',
    title: 'Визуальный свояк №49',
    team: 'Наши полномочия всё',
    startsAt: '2026-12-21T19:30:00+03:00',
    location: 'BarBQ · Ломоносова, 16',
    price: '700 ₽ с человека',
    status: 'joined',
    booking: 'Бронь подтверждена',
  },
  {
    id: 'first-league',
    title: '60 секунд · Первая лига №4',
    team: 'Сэ ля вин',
    startsAt: '2026-12-22T19:30:00+03:00',
    location: 'ЕдаВеда · Петроградская наб., 20',
    price: '2 100 ₽ за команду',
    status: 'reserve',
    booking: 'Бронь подтверждена',
  },
  {
    id: 'championship',
    title: 'Межрегиональный чемпионат по интеллектуальным играм',
    team: 'Петербургский клуб любителей интеллектуальных игр «Сэ ля вин»',
    startsAt: '2026-12-24T20:00:00+03:00',
    location: 'Фонотека · Марата, 28',
    price: '600 ₽ с человека',
    status: 'available',
    booking: 'Идёт набор',
  },
];

export function createDemoLoader(scenario: string | null): LoadGames {
  let showError = scenario === 'error';

  return async (tab, signal) => {
    // Let the effect discard a cancelled load before consuming the demo error.
    await Promise.resolve();
    signal.throwIfAborted();

    if (scenario === 'loading') {
      return new Promise((_, reject) => {
        signal.addEventListener('abort', () => reject(signal.reason), { once: true });
      });
    }
    if (showError) {
      showError = false;
      throw new Error('Демонстрационная ошибка загрузки');
    }
    if (scenario === 'empty') return [];
    return tab === 'all' ? games : games.filter(({ status }) => status !== 'available');
  };
}
