import { ApiError, createClient } from '../api/client';
import type { Client, Schema } from '../api/client';
import { initializeTelegram } from './initialize';
import type { TelegramApp } from './initialize';

export type Session = {
  api: Client;
  telegram: TelegramApp;
  expiresAt: number;
};

// Reuse a pending exchange on transport failure. A fresh launch is a new intent.
export function prepareLogin() {
  let previous: string | undefined;
  let exchange: ((signal: AbortSignal) => Promise<Schema['Session']>) | undefined;

  return async (signal: AbortSignal): Promise<Session | undefined> => {
    const telegram = await initializeTelegram();
    signal.throwIfAborted();
    const initData = telegram?.initData;
    if (!telegram || !initData) return;
    if (!exchange || initData !== previous) {
      previous = initData;
      exchange = createClient().command('post', '/auth/telegram', { body: { initData } });
    }
    const session = await exchange(signal);
    return { telegram, api: createClient(session.csrfToken), expiresAt: Date.parse(session.expiresAt) };
  };
}

export function prepareLogout(api: Client) {
  const send = api.command('post', '/auth/logout', {});
  let attempted = false;
  return async (signal: AbortSignal) => {
    // The cookie may already have been revoked before the timeout.
    if (attempted) {
      try {
        await api.get('/me', {}, signal);
      } catch (error) {
        if (error instanceof ApiError && error.status === 401) return;
        throw error;
      }
    }
    attempted = true;
    await send(signal);
  };
}

export function watchActivity(telegram: TelegramApp, change: (active: boolean) => void) {
  let activated = telegram.isActive !== false;
  let focused = true;
  let active: boolean | undefined;
  function update() {
    const next = activated && focused && !document.hidden;
    if (active === next) return;
    active = next;
    change(next);
  }
  function activate() { activated = true; focused = true; update(); }
  function deactivate() { activated = false; update(); }
  function focus() { focused = true; update(); }
  function blur() { focused = false; update(); }
  telegram.onEvent?.('activated', activate);
  telegram.onEvent?.('deactivated', deactivate);
  document.addEventListener('visibilitychange', update);
  window.addEventListener('focus', focus);
  window.addEventListener('blur', blur);
  update();
  return () => {
    telegram.offEvent?.('activated', activate);
    telegram.offEvent?.('deactivated', deactivate);
    document.removeEventListener('visibilitychange', update);
    window.removeEventListener('focus', focus);
    window.removeEventListener('blur', blur);
  };
}
