import { useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { activeRegistration, applyRegistration, gameKey, loadGame, prepareRegistration } from '../api/games';

type Game = Schema['Game'];
type Send = ReturnType<typeof prepareRegistration>;
type RegistrationNotice = { text: string; error?: boolean; retry?: () => void };
type ActionState = { pending: boolean; notice?: RegistrationNotice };

function successMessage(game: Game) {
  const registration = activeRegistration(game);
  if (registration?.status === 'WAITLIST') return `Вы в резерве №${registration.position}`;
  if (registration?.status === 'MAIN') return 'Вы в составе';
  return 'Вы выписались';
}

function rejection(error: ApiError) {
  switch (error.detail?.code) {
    case 'STALE_REGISTRATION': return 'Запись изменилась. Проверьте карточку игры.';
    case 'GAME_FULL': return 'Все места заняты';
    case 'GAME_CANCELLED': return 'Игра отменена';
    case 'REGISTRATION_CLOSED': return 'Запись закрыта';
    default: return 'Не удалось изменить запись. Проверьте карточку игры.';
  }
}

export function useRegistration(api: Client, accessError: (error: unknown) => boolean, update: (game: Game) => void, refresh: () => void) {
  const [actions, setActions] = useState<Record<string, ActionState>>({});
  const [notice, setNotice] = useState<string>();
  const running = useRef(new Set<string>());
  const lifetime = useRef<AbortController>(null);

  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => controller.abort();
  }, []);

  function change(game: Game) {
    const registrationId = activeRegistration(game)?.registrationId;
    if (registrationId ? !game.actions.canLeave : !game.actions.canJoin) return;
    const send = prepareRegistration(api, { teamId: game.teamId, gameId: game.gameId, registrationId });
    void submit(game, registrationId, send, false);
  }

  async function submit(game: Game, registrationId: string | undefined, send: Send, retrying: boolean) {
    const key = gameKey(game);
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted || running.current.has(key)) return;
    running.current.add(key);
    setNotice(undefined);
    setActions(current => ({ ...current, [key]: { pending: true } }));

    let failure: RegistrationNotice | undefined;
    const retry: RegistrationNotice = {
      text: 'Не удалось подтвердить результат записи.',
      error: true,
      retry: () => { void submit(game, registrationId, send, true); },
    };

    async function reconcile(signal: AbortSignal) {
      try {
        const { game: current } = await loadGame(api, game, signal);
        if (signal.aborted) return 'unavailable';
        update(current);
        const registration = activeRegistration(current);
        const resolved = registrationId ? registration?.registrationId !== registrationId : !!registration;
        if (resolved) {
          setNotice(registrationId && registration ? 'Запись изменилась' : successMessage(current));
          return 'resolved';
        }
        if (registrationId ? !current.actions.canLeave : !current.actions.canJoin) {
          failure = { text: 'Запись закрыта', error: true };
          return 'resolved';
        }
        return 'unchanged';
      } catch (error) {
        if (!signal.aborted && accessError(error)) return 'resolved';
        return 'unavailable';
      }
    }

    try {
      if (retrying) {
        const state = await reconcile(signal);
        if (state !== 'unchanged') {
          if (state === 'unavailable') failure = retry;
          return;
        }
      }
      const result = await send(signal);
      if (signal.aborted) return;
      update(applyRegistration(game, result));
      setNotice(result.message);
    } catch (error) {
      if (signal.aborted || accessError(error)) return;
      if (error instanceof ApiError && error.status < 500) {
        failure = { text: rejection(error), error: true };
      } else if (await reconcile(signal) !== 'resolved') {
        failure = retry;
      }
    } finally {
      running.current.delete(key);
      if (!signal.aborted) {
        setActions(current => ({ ...current, [key]: { pending: false, notice: failure } }));
        refresh();
      }
    }
  }

  return { actions, notice, change };
}
