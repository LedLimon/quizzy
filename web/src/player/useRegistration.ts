import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { activeRegistration, applyRegistration, canJoin, gameKey, isNotFound, loadGame, prepareRegistration, requiresCaptainToLeave } from '../api/games';

type Game = Schema['Game'];
type Send = ReturnType<typeof prepareRegistration>;
type RegistrationNotice = {
  text: string;
  retry?: () => void;
  deniedLeave?: { registrationId: string; startsAt: string };
};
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
    case 'SIGNUP_CLOSED': return 'Запись закрыта';
    case 'IDEMPOTENCY_CONFLICT': return 'Запрос изменился. Проверьте текущую запись перед новым действием.';
    default: return 'Не удалось изменить запись. Проверьте карточку игры.';
  }
}

export function useRegistration(api: Client, accessError: (error: unknown) => boolean, update: (game: Game) => void, refresh: () => void) {
  const [actions, setActions] = useState<Record<string, ActionState>>({});
  const [notice, setNotice] = useState<string>();
  const running = useRef(new Set<string>());
  const snapshots = useRef(new Map<string, Game>());
  const lifetime = useRef<AbortController>(null);

  // Only track games with a command in this session. A retry keeps the original
  // consent and idempotency key, but must apply its result to the latest read.
  const observe = useCallback((game: Game) => {
    const key = gameKey(game);
    const previous = snapshots.current.get(key);
    if (!previous) return game;
    if (previous.version > game.version || previous.rosterVersion > game.rosterVersion) return previous;
    snapshots.current.set(key, game);
    return game;
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => controller.abort();
  }, []);

  function change(game: Game) {
    if (activeRegistration(game) ? !game.actions.canLeave : !canJoin(game)) return;
    void submit(game, prepareRegistration(api, game), false);
  }

  async function submit(game: Game, send: Send, retrying: boolean) {
    const key = gameKey(game);
    const original = activeRegistration(game);
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted || running.current.has(key)) return;
    running.current.add(key);
    if (!snapshots.current.has(key)) snapshots.current.set(key, game);
    setNotice(undefined);
    setActions(current => ({ ...current, [key]: { pending: true } }));

    let failure: RegistrationNotice | undefined;
    const retry: RegistrationNotice = {
      text: 'Не удалось подтвердить результат записи.',
      retry: () => { void submit(game, send, true); },
    };

    function handled(error: unknown) {
      if (isNotFound(error)) {
        failure = { text: 'Игра или запись больше недоступна' };
        return true;
      }
      return accessError(error);
    }

    async function reconcile(signal: AbortSignal) {
      try {
        const { game: current } = await loadGame(api, game, signal);
        if (signal.aborted || observe(current) !== current) return 'unavailable';
        update(current);
        const registration = activeRegistration(current);
        if (!!original !== !!registration) {
          setNotice(successMessage(current));
          return 'resolved';
        }
        if (requiresCaptainToLeave(current, Date.now())) return 'resolved';
        // A promotion keeps the ID. A booking can be confirmed without any roster change.
        if (original && (registration?.registrationId !== original.registrationId
          || registration.status !== original.status || current.actions.warnBeforeLeave !== game.actions.warnBeforeLeave)) {
          failure = { text: 'Запись изменилась. Проверьте карточку игры перед выходом.' };
          return 'resolved';
        }
        if (original ? !current.actions.canLeave : !canJoin(current)) {
          failure = { text: 'Запись закрыта' };
          return 'resolved';
        }
        return 'unchanged';
      } catch (error) {
        if (!signal.aborted && handled(error)) return 'resolved';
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
      const current = snapshots.current.get(key)!;
      const updated = applyRegistration(current, result);
      snapshots.current.set(key, updated);
      update(updated);
      setNotice(updated === current ? successMessage(current) : result.message);
    } catch (error) {
      if (signal.aborted || handled(error)) return;
      if (error instanceof ApiError && error.status < 500 && error.status !== 404) {
        failure = error.detail?.code === 'LEAVE_REQUIRES_CAPTAIN' && original ? {
          text: 'До игры час или меньше. Чтобы выписаться, обратитесь к капитану.',
          deniedLeave: { registrationId: original.registrationId, startsAt: game.conditions.startsAt },
        } : { text: rejection(error) };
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

  return { actions, notice, change, observe };
}
