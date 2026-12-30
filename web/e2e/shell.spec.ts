import { expect, test } from '@playwright/test';
import type { Locator, Page } from '@playwright/test';
import { games, mine as myGames, mockApi, mockTelegram } from './telegram';

async function expectTouchTarget(button: Locator) {
  await expect(button).toBeInViewport();
  const { width, height } = await button.evaluate((element) => element.getBoundingClientRect().toJSON());
  expect(width).toBeGreaterThanOrEqual(44);
  expect(height).toBeGreaterThanOrEqual(44);
}

async function expectNoHorizontalScroll(page: Page) {
  const main = page.getByRole('main');
  expect(await main.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
}

const background = { light: 'rgb(247, 247, 252)', dark: 'rgb(25, 25, 36)' };

for (const theme of ['light', 'dark'] as const) {
  test.describe(`${theme} · 320 px`, () => {
    test.use({ colorScheme: theme });

    test('switches tabs and shows long names and textual statuses', async ({ page, baseURL }) => {
      await mockTelegram(page);
      const personal = structuredClone(myGames);
      Object.assign(personal.items[1].game.myRegistration, { status: 'WAITLIST', position: 1 });
      await page.route('**/api/v1/me/games', route => route.fulfill({ json: personal }));
      const game = structuredClone(games.items[0]);
      game.conditions.title = 'Межрегиональный чемпионат по интеллектуальным играм';
      game.teamName = 'Петербургский клуб любителей интеллектуальных игр «Сэ ля вин»';
      game.roster = { ...game.roster, mainCount: 3, availableSeats: 2, canWaitlist: false };
      game.actions.canJoin = true;
      game.actions.canLeave = false;
      await page.route('**/api/v1/games?*', route => route.fulfill({
        json: { items: [{ ...game, myRegistration: null }], nextCursor: null },
      }));
      const requests: string[] = [];
      page.on('request', (request) => requests.push(request.url()));
      await page.goto('/');

      const nav = page.getByRole('navigation', { name: 'Разделы' });
      const mine = nav.getByRole('button', { name: 'Мои игры' });
      const all = nav.getByRole('button', { name: 'Все игры' });
      await expect(page.locator('.shell')).toHaveCSS('background-color', background[theme]);
      await expect(page.getByRole('heading', { name: 'Мои игры', exact: true })).toBeVisible();
      await expect(mine).toHaveAttribute('aria-current', 'page');
      await expect(page.getByText('В составе', { exact: true })).toBeInViewport();
      const reserve = page.getByText('В резерве', { exact: true });
      await reserve.scrollIntoViewIfNeeded();
      await expect(reserve).toBeInViewport();
      await expectTouchTarget(mine);
      await expectTouchTarget(all);

      await all.tap();
      await expect(all).toHaveAttribute('aria-current', 'page');
      await expect(page.getByRole('heading', { name: 'Все игры', exact: true })).toBeVisible();
      const championship = page.getByRole('article').filter({ hasText: 'Межрегиональный чемпионат' });
      const title = championship.getByRole('heading');
      await expect(title).toHaveText('Межрегиональный чемпионат по интеллектуальным играм');
      const team = championship.getByText('Петербургский клуб любителей интеллектуальных игр «Сэ ля вин»');
      await expect(team).toBeVisible();
      await team.scrollIntoViewIfNeeded();
      await expect(team).toBeInViewport();
      for (const label of [title, team]) {
        const textFits = await label.evaluate((element) => {
          const text = document.createRange();
          text.selectNodeContents(element);
          const bounds = text.getBoundingClientRect();
          const card = element.closest('article')!.getBoundingClientRect();
          return bounds.left >= card.left && bounds.right <= card.right;
        });
        expect(textFits).toBe(true);
      }
      await expect(championship.getByText('Есть места', { exact: true })).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectTouchTarget(mine);

      await mine.tap();
      await expect(mine).toHaveAttribute('aria-current', 'page');
      await expect(championship).toHaveCount(0);
      expect(await page.getByRole('main').evaluate((main) => main.scrollTop)).toBe(0);
      expect(requests.filter(url => new URL(url).origin !== baseURL)).toEqual([]);
    });

    test('shows loading, empty and error states with working actions', async ({ page }) => {
      await mockTelegram(page);
      const lists = /\/api\/v1\/(me\/)?games(\?|$)/;
      await page.route(lists, () => {});
      await page.goto('/');
      await expect(page.getByRole('status')).toHaveText('Загружаем игры…');
      await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
      await expect(page.getByRole('heading', { name: 'Все игры', exact: true })).toBeVisible();
      await expect(page.getByRole('status')).toHaveText('Загружаем игры…');

      await page.unroute(lists);
      await page.route(lists, route => route.fulfill({ json: { items: [], nextCursor: null } }));
      await page.goto('/');
      await expect(page.getByRole('status')).toHaveText('У вас пока нет записей');
      const showAll = page.getByRole('button', { name: 'Посмотреть все игры' });
      await expectTouchTarget(showAll);
      await showAll.tap();
      await expect(page.getByRole('status')).toHaveText('Пока нет доступных игр');
      await expectNoHorizontalScroll(page);

      await page.unroute(lists);
      await page.route(lists, route => route.fulfill({ status: 500 }), { times: 1 });
      await page.goto('/');
      await expect(page.getByRole('alert')).toHaveText('Не удалось загрузить игры');
      const retry = page.getByRole('button', { name: 'Повторить' });
      await expectTouchTarget(retry);
      await retry.tap();
      await expect(page.getByRole('alert')).toHaveCount(0);
      await expect(page.getByRole('heading', { name: '60 секунд' }).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  });
}

test('applies changing theme and safe areas exposed by the Telegram SDK', async ({ page }) => {
  await mockApi(page);
  await page.emulateMedia({ colorScheme: 'light' });
  await page.route('https://telegram.org/js/telegram-web-app.js?65', (route) => route.fulfill({
    contentType: 'application/javascript',
    body: `
      const root = document.documentElement;
      window.Telegram = { WebApp: { initData: 'sdk-example', ready: () => { root.dataset.telegramReady = 'yes'; } } };
      const set = (name, value) => root.style.setProperty('--tg-' + name, value);
      set('color-scheme', 'dark');
      set('viewport-stable-height', '600px');
      set('safe-area-inset-top', '14px');
      set('content-safe-area-inset-top', '22px');
      set('safe-area-inset-right', '6px');
      set('content-safe-area-inset-right', '7px');
      set('safe-area-inset-bottom', '12px');
      set('content-safe-area-inset-bottom', '16px');
      set('safe-area-inset-left', '4px');
      set('content-safe-area-inset-left', '5px');
      window.addEventListener('telegram-mock-change', () => {
        set('color-scheme', 'light');
        set('content-safe-area-inset-top', '8px');
      });
    `,
  }));

  await page.goto('/#tgWebAppVersion=8.0');
  await expect(page.locator('html')).toHaveAttribute('data-telegram-ready', 'yes');
  const shell = page.locator('.shell');
  const content = page.locator('.shell-content');
  const nav = page.getByRole('navigation');
  await expect(shell).toHaveCSS('background-color', background.dark);
  await expect(shell).toHaveCSS('height', '600px');
  await expect(content).toHaveCSS('padding-top', '56px');
  await expect(content).toHaveCSS('padding-left', '25px');
  await expect(content).toHaveCSS('padding-right', '29px');
  await expect(nav).toHaveCSS('padding-bottom', '34px');
  await expectTouchTarget(nav.getByRole('button', { name: 'Все игры' }));
  await expectNoHorizontalScroll(page);

  await page.emulateMedia({ colorScheme: 'dark' });
  await page.evaluate(() => window.dispatchEvent(new Event('telegram-mock-change')));
  await expect(shell).toHaveCSS('background-color', background.light);
  await expect(content).toHaveCSS('padding-top', '42px');
});
