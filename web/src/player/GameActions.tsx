import { useState } from 'react';
import type { Schema } from '../api/client';
import { activeRegistration, canJoin, gameKey } from '../api/games';
import type { useRegistration } from './useRegistration';

export function GameActions({ game, registration, requiresCaptain }: {
  game: Schema['Game'];
  registration: ReturnType<typeof useRegistration>;
  requiresCaptain: boolean;
}) {
  const myRegistration = activeRegistration(game);
  const [confirmId, setConfirmId] = useState<string>();
  const state = registration.actions[gameKey(game)];
  const denial = state?.notice?.deniedLeave;
  const denied = denial && game.status === 'PUBLISHED' && myRegistration?.status === 'MAIN'
    && denial.registrationId === myRegistration.registrationId && denial.startsAt === game.conditions.startsAt;
  const notice = !denial || denied ? state?.notice : undefined;
  const canLeave = !!myRegistration && game.actions.canLeave && !denied;
  const join = !myRegistration && canJoin(game);
  const warn = canLeave && myRegistration.status === 'MAIN' && game.actions.warnBeforeLeave;
  if (confirmId && (!warn || confirmId !== myRegistration?.registrationId)) setConfirmId(undefined);
  if (!canLeave && !join && !notice && !requiresCaptain && !state?.pending) return null;

  const label = canLeave ? (myRegistration.status === 'WAITLIST' ? 'Выйти из резерва' : 'Выписаться')
    : game.roster.mainCount < game.roster.capacity ? 'Записаться' : 'Встать в резерв';
  return (
    <div className="registration-actions" aria-busy={state?.pending || undefined}>
      {notice && <p role="alert">{notice.text}</p>}
      {requiresCaptain && !denied && (
        <p>Выписаться можно через капитана{game.captain && ` (${game.captain.displayName})`}.</p>
      )}
      {notice?.retry ? (
        <button className="action" type="button" onClick={notice.retry}>Повторить запрос</button>
      ) : warn && confirmId === myRegistration.registrationId ? (
        <div className="leave-confirmation">
          <p>Если вы выпишетесь, подтверждённое место может перейти первому игроку из резерва.</p>
          <button className="action" type="button" onClick={() => {
            setConfirmId(undefined);
            registration.change(game);
          }}>Подтвердить выход</button>
          <button className="game-text-action" type="button" onClick={() => setConfirmId(undefined)}>Остаться в составе</button>
        </div>
      ) : (join || canLeave || state?.pending) && (
        <button className="action" type="button" disabled={state?.pending} onClick={() => {
          if (warn) setConfirmId(myRegistration.registrationId);
          else registration.change(game);
        }}>{state?.pending ? 'Отправляем…' : label}</button>
      )}
    </div>
  );
}
