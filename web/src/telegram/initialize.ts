export interface TelegramApp {
  initData: string;
  isActive?: boolean;
  ready(): void;
  onEvent?(event: 'activated' | 'deactivated', listener: () => void): void;
  offEvent?(event: 'activated' | 'deactivated', listener: () => void): void;
}

declare global {
  interface Window {
    Telegram?: { WebApp?: TelegramApp };
  }
}

let loading: Promise<void> | undefined;

export async function initializeTelegram() {
  if (!window.Telegram?.WebApp) {
    const launch = new URLSearchParams(window.location.hash.slice(1));
    if (!launch.has('tgWebAppVersion') && !launch.has('tgWebAppData')) return;
    loading ??= new Promise<void>((resolve, reject) => {
      const script = document.createElement('script');
      script.src = 'https://telegram.org/js/telegram-web-app.js?65';
      script.onload = () => resolve();
      script.onerror = () => {
        loading = undefined;
        script.remove();
        reject(new Error('Telegram SDK'));
      };
      document.head.append(script);
    });
    await loading;
  }
  const app = window.Telegram?.WebApp;
  app?.ready();
  return app;
}
