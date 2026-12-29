import { useCallback, useEffect, useState } from 'react';
import { ApiError } from '../api/client';
import { StateMessage } from '../shared/StateMessage';
import logo from '../shared/quizzy.svg';
import { prepareLogin, prepareLogout } from '../telegram/session';
import type { Session } from '../telegram/session';
import { Schedule } from './Schedule';
import { CaptainSchedule } from '../captain/Schedule';
import { TeamManagement } from '../captain/TeamManagement';

type Pending =
  | { status: 'login'; login: ReturnType<typeof prepareLogin> }
  | { status: 'logout'; revoke: ReturnType<typeof prepareLogout> };

type State =
  | Pending
  | { status: 'active'; session: Session }
  | { status: 'notice'; title: string; error?: boolean; retry?: Pending };

export function App() {
  const [state, setState] = useState<State>(() => ({ status: 'login', login: prepareLogin() }));
  const expire = useCallback(() => {
    setState({ status: 'notice', error: true, title: 'Сессия истекла. Войдите снова через Telegram.' });
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;

    async function connect() {
      if (state.status !== 'login' && state.status !== 'logout') return;
      try {
        if (state.status === 'logout') {
          await state.revoke(signal);
          if (!signal.aborted) setState({ status: 'notice', title: 'Вы вышли из Quizzy' });
          return;
        }
        const session = await state.login(signal);
        if (signal.aborted) return;
        if (!session) {
          setState({ status: 'notice', title: 'Откройте Quizzy в Telegram из сообщения в командном чате.' });
        } else if (!Number.isFinite(session.expiresAt) || session.expiresAt <= Date.now()) {
          expire();
        } else {
          setState({ status: 'active', session });
        }
      } catch (error) {
        if (signal.aborted) return;
        if (error instanceof ApiError && (error.status === 401 || error.detail?.code === 'INVALID_CSRF')) {
          if (state.status === 'logout') expire();
          else setState({ status: 'notice', error: true, title: 'Не удалось подтвердить вход. Откройте Quizzy заново в Telegram.' });
          return;
        }
        const title = state.status === 'logout' ? 'Не удалось подтвердить выход'
          : error instanceof ApiError && error.status === 503 ? 'Не удалось проверить членство в чате'
          : 'Не удалось войти через Telegram';
        setState({ status: 'notice', error: true, title, retry: state });
      }
    }

    void connect();
    return () => controller.abort();
  }, [state, expire]);

  if (state.status === 'active') {
    const logout = () => setState({ status: 'logout', revoke: prepareLogout(state.session.api) });
    return <TeamManagement value={(team, accessError) => (
      <CaptainSchedule key={team.teamId} team={team} api={state.session.api} telegram={state.session.telegram} accessError={accessError} />
    )}>
      <Schedule session={state.session} expire={expire} logout={logout} />
    </TeamManagement>;
  }

  return (
    <div className="shell">
      <main className="shell-scroll">
        <div className="shell-content">
          <header className="shell-header">
            <div className="wordmark"><img src={logo} alt="" width="34" height="34" />Quizzy</div>
          </header>
          {state.status === 'notice' ? (
            <StateMessage kind={state.error ? 'error' : 'empty'} title={state.title} action={{
              label: state.retry ? 'Повторить' : 'Войти снова',
              onClick: () => setState(state.retry ?? { status: 'login', login: prepareLogin() }),
            }} />
          ) : (
            <StateMessage kind="loading" title={state.status === 'login' ? 'Входим через Telegram…' : 'Выходим…'} />
          )}
        </div>
      </main>
    </div>
  );
}
