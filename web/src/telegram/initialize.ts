declare global {
  interface Window {
    Telegram?: { WebApp?: { ready(): void } };
  }
}

export function initializeTelegram() {
  const launchParams = new URLSearchParams(window.location.hash.slice(1));
  if (!launchParams.has('tgWebAppVersion') && !launchParams.has('tgWebAppData')) {
    return;
  }

  if (document.getElementById('telegram-web-app')) return;

  // The SDK updates its CSS variables when the host changes theme or insets.
  const script = document.createElement('script');
  script.id = 'telegram-web-app';
  script.src = 'https://telegram.org/js/telegram-web-app.js?65';
  script.addEventListener('load', () => window.Telegram?.WebApp?.ready(), { once: true });
  document.head.append(script);
}
