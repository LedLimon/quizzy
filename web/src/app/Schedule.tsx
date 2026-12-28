import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Schema } from '../api/client';
import { loadGames } from '../api/games';
import type { ScheduleItem } from '../api/games';
import { GameCard } from '../shared/GameCard';
import { Icon } from '../shared/Icon';
import { StateMessage } from '../shared/StateMessage';
import { watchActivity } from '../telegram/session';
import type { Session } from '../telegram/session';
import logo from '../shared/quizzy.svg';
import { TeamManagement } from '../captain/TeamManagement';

const tabs = [
  { id: 'mine', label: 'Мои игры', icon: 'calendar' },
  { id: 'all', label: 'Все игры', icon: 'grid' },
] as const;
type Tab = (typeof tabs)[number]['id'];
const roles = { PLAYER: 'Игрок', CAPTAIN: 'Капитан', ADMIN: 'Администратор' };

type Profile = { me: Schema['Me']; signal: AbortSignal };

export function Schedule({ session, expire, logout }: {
  session: Session;
  expire: () => void;
  logout: () => void;
}) {
  const [tab, setTab] = useState<Tab>('mine');
  const [selected, setSelected] = useState<string>();
  const [profile, setProfile] = useState<Profile>();
  const [problem, setProblem] = useState('');
  const [attempt, setAttempt] = useState(0);
  const userId = useRef<string | undefined>(undefined);
  const scroll = useRef<HTMLElement>(null);
  const allTab = useRef<HTMLButtonElement>(null);

  const accessError = useCallback((error: unknown) => {
    if (!(error instanceof ApiError)) return false;
    if (error.status === 401 || error.detail?.code === 'INVALID_CSRF') {
      expire();
    } else if ([403, 404, 503].includes(error.status)) {
      setProfile(undefined);
      setProblem(error.status === 503 ? 'Не удалось проверить членство в чате' : 'Нет доступа. Откройте Quizzy из закрепа своей команды.');
    } else {
      return false;
    }
    return true;
  }, [expire]);

  useEffect(() => {
    let timer: number | undefined;
    let request: AbortController | undefined;
    const expiry = window.setTimeout(expire, session.expiresAt - Date.now());

    async function refresh() {
      if (Date.now() >= session.expiresAt) return expire();
      request?.abort();
      request = new AbortController();
      const { signal } = request;
      try {
        const me = await session.api.get('/me', {}, signal);
        if (signal.aborted) return;
        // A second WebView can replace our same-origin cookie.
        if (userId.current && userId.current !== me.userId) return expire();
        userId.current = me.userId;
        setSelected(current => {
          const id = current ?? me.suggestedTeamId ?? '';
          return me.teams.some(team => team.teamId === id) ? id : '';
        });
        setProfile({ me, signal });
        setProblem('');
      } catch (error) {
        if (!signal.aborted && !accessError(error)) setProblem('Не удалось обновить профиль');
      }
    }

    function stop() {
      window.clearInterval(timer);
      request?.abort();
    }
    const unwatch = watchActivity(session.telegram, active => {
      stop();
      if (active) {
        void refresh();
        timer = window.setInterval(refresh, 15000);
      }
    });
    return () => {
      stop();
      unwatch();
      window.clearTimeout(expiry);
    };
  }, [session, attempt, accessError, expire]);

  function selectTab(next: Tab) {
    if (next !== tab && scroll.current) scroll.current.scrollTop = 0;
    setTab(next);
  }

  const teams = profile?.me.teams ?? [];
  const team = teams.find(t => t.teamId === selected);
  const filter = tab === 'all' && team ? team.teamId : '';
  const connected = teams.length > 0;
  const retry = () => { setProblem(''); setAttempt(n => n + 1); };

  return (
    <div className="shell">
      <main className="shell-scroll" ref={scroll}>
        <div className="shell-content">
          <header className="shell-header">
            <div className="account">
              <div className="wordmark"><img src={logo} alt="" width="34" height="34" />Quizzy</div>
              <button type="button" onClick={logout}>Выйти</button>
            </div>
            {connected && <h1>{tab === 'mine' ? 'Мои игры' : 'Все игры'}</h1>}
            {connected && tab === 'all' && (
              <>
                <select aria-label="Команда" value={filter} onChange={event => setSelected(event.target.value)}>
                  <option value="">Все команды</option>
                  {teams.map(t => <option key={t.teamId} value={t.teamId}>{t.teamName}</option>)}
                </select>
                {team && <p>{roles[team.role]}{team.canManageTeam && ' · Управление командой'}</p>}
                {team?.canManageTeam && <TeamManagement.Consumer>
                  {render => render(team, accessError)}
                </TeamManagement.Consumer>}
              </>
            )}
          </header>
          {problem && <StateMessage kind="error" title={problem} action={{ label: 'Повторить', onClick: retry }} />}
          {!profile && !problem && <StateMessage kind="loading" title="Проверяем членство…" />}
          {profile && !connected && (
            <section className="state-message">
              <h1>Как подключиться</h1>
              <p>Откройте закреп в чате команды и нажмите «Мои игры». Если закрепа нет, попросите администратора добавить бота и выполнить /setup.</p>
              <button className="action" type="button" onClick={retry}>Проверить снова</button>
            </section>
          )}
          {profile && connected && (
            <GameList
              key={JSON.stringify([teams.map(t => [t.teamId, t.role, t.canManageTeam]), tab, filter])}
              session={session} profile={profile} tab={tab} filter={filter} accessError={accessError}
              showAll={() => { selectTab('all'); allTab.current?.focus(); }}
              reset={() => setSelected('')}
            />
          )}
        </div>
      </main>
      {connected && (
        <nav className="shell-nav" aria-label="Разделы">
          {tabs.map(({ id, label, icon }) => (
            <button
              key={id}
              ref={id === 'all' ? allTab : undefined}
              type="button"
              aria-current={tab === id ? 'page' : undefined}
              onClick={() => selectTab(id)}
            >
              <Icon name={icon} size={23} />
              {label}
            </button>
          ))}
        </nav>
      )}
    </div>
  );
}

function GameList({ session, profile, tab, filter, accessError, showAll, reset }: {
  session: Session;
  profile: Profile;
  tab: Tab;
  filter: string;
  accessError: (error: unknown) => boolean;
  showAll: () => void;
  reset: () => void;
}) {
  const [games, setGames] = useState<ScheduleItem[]>();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const signal = AbortSignal.any([profile.signal, controller.signal]);
    if (signal.aborted) return;
    loadGames(session.api, tab, filter, signal).then(
      items => {
        if (signal.aborted) return;
        setFailed(false);
        setGames(items.filter(({ game }) =>
          profile.me.teams.some(t => t.teamId === game.teamId) && (!filter || game.teamId === filter)));
      },
      error => {
        if (!signal.aborted && !accessError(error)) setFailed(true);
      },
    );
    return () => controller.abort();
  }, [session, profile, tab, filter, attempt, accessError]);

  if (!games && !failed) return <StateMessage kind="loading" title="Загружаем игры…" />;
  if (!failed && games?.length === 0) {
    return tab === 'mine' ? (
      <StateMessage kind="empty" title="У вас пока нет записей" action={{ label: 'Посмотреть все игры', onClick: showAll }} />
    ) : (
      <StateMessage kind="empty" title="Пока нет доступных игр"
        action={filter ? { label: 'Сбросить фильтры', onClick: reset } : undefined} />
    );
  }

  return (
    <>
      {failed && <StateMessage kind="error" title="Не удалось загрузить игры"
        action={{ label: 'Повторить', onClick: () => { setFailed(false); setAttempt(n => n + 1); } }} />}
      {games && (
        <ul className="games" aria-label="Расписание">
          {games.map(({ game, overlaps }, index) => (
            <li key={game.gameId}>
              <GameCard game={game} featured={index === 0} overlaps={!!overlaps?.length} />
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
