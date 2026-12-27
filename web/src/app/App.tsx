import { useEffect, useRef, useState } from 'react';
import { GameCard } from '../shared/GameCard';
import type { Game } from '../shared/GameCard';
import { Icon } from '../shared/Icon';
import { StateMessage } from '../shared/StateMessage';
import { initializeTelegram } from '../telegram/initialize';
import logo from '../shared/quizzy.svg';

const tabs = [
  { id: 'mine', label: 'Мои игры', icon: 'calendar' },
  { id: 'all', label: 'Все игры', icon: 'grid' },
] as const;

export type Tab = (typeof tabs)[number]['id'];
export type LoadGames = (tab: Tab, signal: AbortSignal) => Promise<readonly Game[]>;

type GamesState =
  | { status: 'loading' }
  | { status: 'error' }
  | { status: 'ready'; games: readonly Game[] };

function GameList({ tab, loadGames, showAll }: {
  tab: Tab;
  loadGames: LoadGames;
  showAll: () => void;
}) {
  const [state, setState] = useState<GamesState>({ status: 'loading' });
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;

    loadGames(tab, signal).then(
      (games) => {
        if (!signal.aborted) setState({ status: 'ready', games });
      },
      () => {
        if (!signal.aborted) setState({ status: 'error' });
      },
    );

    return () => controller.abort();
  }, [tab, loadGames, attempt]);

  if (state.status === 'loading') {
    return <StateMessage kind="loading" title="Загружаем игры…" />;
  }

  if (state.status === 'error') {
    return (
      <StateMessage
        kind="error"
        title="Не удалось загрузить игры"
        action={{
          label: 'Повторить',
          onClick: () => {
            setState({ status: 'loading' });
            setAttempt(attempt + 1);
          },
        }}
      />
    );
  }

  if (state.games.length === 0) {
    return tab === 'mine' ? (
      <StateMessage
        kind="empty"
        title="У вас пока нет записей"
        action={{ label: 'Посмотреть все игры', onClick: showAll }}
      />
    ) : (
      <StateMessage kind="empty" title="Пока нет доступных игр" />
    );
  }

  return (
    <ul className="games" aria-label="Расписание">
      {state.games.map((game, index) => (
        <li key={game.id}>
          <GameCard game={game} featured={index === 0} />
        </li>
      ))}
    </ul>
  );
}

export function App({ loadGames }: { loadGames: LoadGames }) {
  const [activeTab, setActiveTab] = useState<Tab>('mine');
  const scroll = useRef<HTMLElement>(null);
  const allTab = useRef<HTMLButtonElement>(null);

  useEffect(initializeTelegram, []);

  function selectTab(tab: Tab) {
    if (tab !== activeTab && scroll.current) scroll.current.scrollTop = 0;
    setActiveTab(tab);
  }

  function showAll() {
    selectTab('all');
    allTab.current?.focus();
  }

  return (
    <div className="shell">
      <main className="shell-scroll" ref={scroll}>
        <div className="shell-content">
          <header className="shell-header">
            <div className="wordmark"><img src={logo} alt="" width="34" height="34" />Quizzy</div>
            <h1>{activeTab === 'mine' ? 'Мои игры' : 'Все игры'}</h1>
            <p>Демонстрационное расписание</p>
          </header>
          <GameList key={activeTab} tab={activeTab} loadGames={loadGames} showAll={showAll} />
        </div>
      </main>
      <nav className="shell-nav" aria-label="Разделы">
        {tabs.map(({ id, label, icon }) => (
          <button
            key={id}
            ref={id === 'all' ? allTab : undefined}
            type="button"
            aria-current={activeTab === id ? 'page' : undefined}
            onClick={() => selectTab(id)}
          >
            <Icon name={icon} size={23} />
            {label}
          </button>
        ))}
      </nav>
    </div>
  );
}
