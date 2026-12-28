import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Schema } from '../api/client';
import { isNotFound } from '../api/games';
import { PlayerGames } from '../player/PlayerGames';
import { Icon } from '../shared/Icon';
import { StateMessage } from '../shared/StateMessage';
import { watchActivity } from '../telegram/session';
import type { Session } from '../telegram/session';
import logo from '../shared/quizzy.svg';
import { TeamManagement } from '../captain/TeamManagement';
import { TeamSettings } from '../captain/TeamSettings';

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
  const [opened, setOpened] = useState<Schema['Game']>();
  const [profile, setProfile] = useState<Profile>();
  const [problem, setProblem] = useState('');
  const [attempt, setAttempt] = useState(0);
  const userId = useRef<string | undefined>(undefined);
  const savedZones = useRef(new Map<string, { memberId: string; previous: string; timeZone: string }>());
  const scroll = useRef<HTMLElement>(null);
  const allTab = useRef<HTMLButtonElement>(null);

  const accessError = useCallback((error: unknown) => {
    if (!(error instanceof ApiError)) return false;
    if (error.status === 401 || error.detail?.code === 'INVALID_CSRF') {
      expire();
    } else if (error.status === 403 || isNotFound(error) || error.detail?.code === 'MEMBERSHIP_UNAVAILABLE') {
      setProfile(undefined);
      setOpened(undefined);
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
        // A profile read can still return the zone from before the settings write.
        // Keep only that field until /me catches up, always accepting fresh permissions.
        for (const [teamId, saved] of savedZones.current) {
          const member = me.teams.find(t => t.teamId === teamId && t.memberId === saved.memberId);
          if (member?.timeZone === saved.previous) member.timeZone = saved.timeZone;
          else savedZones.current.delete(teamId);
        }
        setSelected(current => {
          const id = current ?? me.suggestedTeamId ?? '';
          return me.teams.some(team => team.teamId === id) ? id : '';
        });
        setProfile({ me, signal });
        setProblem('');
      } catch (error) {
        if (!signal.aborted && !accessError(error)) {
          setProblem('Не удалось обновить профиль');
        }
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
    if ((next !== tab || opened) && scroll.current) scroll.current.scrollTop = 0;
    setOpened(undefined);
    setTab(next);
  }

  function openCard(game?: Schema['Game']) {
    if (scroll.current) scroll.current.scrollTop = 0;
    setOpened(game);
  }

  const teams = profile?.me.teams ?? [];
  const team = teams.find(t => t.teamId === selected);
  const filter = tab === 'all' && team ? team.teamId : '';
  const connected = teams.length > 0;
  const visibleGame = opened && teams.some(team => team.teamId === opened.teamId) ? opened : undefined;
  const retry = () => { setProblem(''); setAttempt(n => n + 1); };

  function refreshProfile(hide: boolean, timeZone?: string) {
    if (hide) setProfile(undefined);
    else if (team && timeZone && timeZone !== team.timeZone) {
      const { teamId, memberId } = team;
      savedZones.current.set(teamId, { memberId, previous: team.timeZone, timeZone });
      setProfile(current => current && {
        ...current,
        me: { ...current.me, teams: current.me.teams.map(t =>
          t.teamId === teamId && t.memberId === memberId ? { ...t, timeZone } : t) },
      });
    }
    retry();
  }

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
            {connected && tab === 'all' && !visibleGame && (
              <>
                <select aria-label="Команда" value={filter} onChange={event => setSelected(event.target.value)}>
                  <option value="">Все команды</option>
                  {teams.map(t => <option key={t.teamId} value={t.teamId}>{t.teamName}</option>)}
                </select>
                {team && <p>{roles[team.role]}{team.canManageTeam && ' · Управление командой'}</p>}
                {team?.canManageTeam && <div className="settings-actions">
                  <TeamManagement.Consumer>
                    {render => render(team, accessError)}
                  </TeamManagement.Consumer>
                  <TeamSettings key={[team.teamId, team.memberId, team.role, team.canChangeRoles, team.canDisconnect].join(':')}
                    team={team} api={session.api} accessError={accessError} refreshProfile={refreshProfile} />
                </div>}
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
            <PlayerGames
              key={JSON.stringify(teams.map(t => [t.teamId, t.role, t.canManageTeam]))}
              session={session} profile={profile} tab={tab} filter={filter} accessError={accessError}
              showAll={() => { selectTab('all'); allTab.current?.focus(); }}
              resetTeam={() => setSelected('')}
              opened={visibleGame} open={openCard} close={() => openCard()}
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
