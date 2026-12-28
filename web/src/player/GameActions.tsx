import { useState } from 'react';
import type { Schema } from '../api/client';
import { activeRegistration, gameKey } from '../api/games';
import type { useRegistration } from './useRegistration';

export function GameActions({ game, registration }: {
  game: Schema['Game'];
  registration: ReturnType<typeof useRegistration>;
}) {
  const myRegistration = activeRegistration(game);
  const [confirmId, setConfirmId] = useState<string>();
  const state = registration.actions[gameKey(game)];
  const canLeave = !!myRegistration && game.actions.canLeave;
  const canJoin = !myRegistration && game.actions.canJoin;
  const warn = canLeave && myRegistration.status === 'MAIN' && game.actions.warnBeforeLeave;
  if (!canLeave && !canJoin && !state?.notice && !state?.pending) return null;

  const label = canLeave ? (myRegistration.status === 'WAITLIST' ? 'Выйти из резерва' : 'Выписаться')
    : game.roster.mainCount < game.roster.capacity ? 'Записаться' : 'Встать в резерв';
  return (
    <div className="registration-actions" aria-busy={state?.pending || undefined}>
      {state?.notice && <p role="alert">{state.notice.text}</p>}
      {state?.notice?.retry ? (
        <button className="action" type="button" onClick={state.notice.retry}>Повторить запрос</button>
      ) : warn && confirmId === myRegistration.registrationId ? (
        <div className="leave-confirmation">
          <p>Если вы выпишетесь, подтверждённое место может перейти первому игроку из резерва.</p>
          <button className="action" type="button" onClick={() => {
            setConfirmId(undefined);
            registration.change(game);
          }}>Подтвердить выход</button>
          <button className="game-text-action" type="button" onClick={() => setConfirmId(undefined)}>Остаться в составе</button>
        </div>
      ) : (canJoin || canLeave || state?.pending) && (
        <button className="action" type="button" disabled={state?.pending} onClick={() => {
          if (warn) setConfirmId(myRegistration.registrationId);
          else registration.change(game);
        }}>{state?.pending ? 'Отправляем…' : label}</button>
      )}
    </div>
  );
}
