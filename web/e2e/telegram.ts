import type { Page } from '@playwright/test';
import me from '../../contracts/examples/me.json' with { type: 'json' };
import games from '../../contracts/examples/games.json' with { type: 'json' };
import mine from '../../contracts/examples/my-games.json' with { type: 'json' };

export { me, games, mine };
export const initData = 'start_param=north&query_id=test%2Bonly%3D&hash=example-only';
export const csrfToken = 'csrf-example-only';

export async function mockTelegram(page: Page, data = initData) {
  await page.addInitScript((initData) => {
    window.Telegram = { WebApp: { ready() {}, initData } };
  }, data);
  await mockApi(page);
}

export async function mockApi(page: Page) {
  await page.route('**/api/v1/**', (route) => {
    const url = new URL(route.request().url());
    const team = url.searchParams.get('teamId');
    switch (url.pathname) {
      case '/api/v1/auth/telegram':
        return route.fulfill({
          headers: { 'Set-Cookie': 'quizzy_session=example; HttpOnly; Path=/api/v1' },
          json: { csrfToken, expiresAt: new Date(Date.now() + 3600000).toISOString() },
        });
      case '/api/v1/auth/logout':
        return route.fulfill({ status: 204 });
      case '/api/v1/me':
        return route.fulfill({ json: me });
      case '/api/v1/me/games':
        return route.fulfill({ json: mine });
      case '/api/v1/games':
        return route.fulfill({ json: { ...games, items: games.items.filter(g => !team || g.teamId === team) } });
      default:
        return route.abort();
    }
  });
}
