import { expect } from '@playwright/test';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/api/client';
import { test, dima } from './backend';
import { openApp, week } from './week';

test.use({ ignoreHTTPSErrors: true });
test.setTimeout(90_000);

test('A31–A33 · явка и замена в архиве после перезапуска, конфликт двух капитанских сессий',
  async ({ backend, page, browser }) => {
    const { a, b, a1 } = await week(backend);
    const detail = () => a.api<Schema['GameDetail']>(a1);
    await a.api(a1 + '/registrations/me', 'PUT');
    const members = await a.api<Schema['Members']>(a.path + '/members');
    for (const { memberId } of members.items.filter(m => m.role === 'PLAYER').slice(0, 6)) {
      await a.api(a1 + '/registrations', 'POST', { memberId });
    }
    // Two guests with the same name, one in each list.
    for (const guestName of ['Саша', 'Саша', 'Ира']) {
      await a.api(a1 + '/registrations', 'POST', { guestName });
    }
    await backend.idle();
    const { game, lineup } = await detail();
    await backend.finish(game.gameId);
    await backend.idle();
    const archive = (p: Page) => p.getByRole('button', { name: 'Архив', exact: true }).tap();
    const edit = (p: Page) => p.getByRole('button', { name: 'Изменить итоги' }).tap();
    const save = (p: Page) => p.getByRole('button', { name: 'Сохранить итоги' }).tap();
    const score = (p: Page) => p.getByRole('textbox', { name: 'Баллы' });
    const card = page.getByRole('article', { name: game.conditions.title });
    const outcome = page.getByRole('region', { name: 'Итоги игры' });
    const reserve = page.getByRole('group', { name: 'Резерв' });

    await openApp(page, backend.url, dima, a.key);
    await archive(page);
    await card.getByRole('button', { name: 'Внести итоги' }).tap();
    await expect(page.getByRole('checkbox', { checked: true })).toHaveCount(8);
    await expect(reserve.getByRole('checkbox', { checked: false })).toHaveCount(2);
    await page.getByRole('button', { name: 'К архиву' }).tap();
    expect((await detail()).game.result).toBeNull();

    await card.getByRole('button', { name: 'Внести итоги' }).tap();
    await save(page);
    await expect(outcome).toContainText('Явка · 8');
    expect((await detail()).game.result).toMatchObject({ version: 1, score: null, place: null, totalTeams: null });

    await edit(page);
    await page.getByRole('checkbox', { name: 'Дима' }).tap();
    await score(page).fill('48,5');
    await page.getByRole('textbox', { name: 'Место' }).fill('3');
    await save(page);
    await expect(outcome).toContainText('Явка · 7');
    await expect(outcome).toContainText('3-е место');
    await page.getByRole('button', { name: 'К архиву' }).tap();
    await expect(card).toContainText('Не пришёл');
    await edit(page);
    await expect(score(page)).toHaveValue('48,5');
    await reserve.getByRole('checkbox', { name: /Саша/ }).tap();
    await page.getByRole('textbox', { name: 'Всего команд' }).fill('25');
    await save(page);
    await expect(outcome).toContainText('3-е место из 25');

    await backend.restart();
    await page.reload();
    await archive(page);
    for (const text of ['Баллы · 48,5', '3-е место из 25', 'Явка · 8', 'Не пришёл']) {
      await expect(card).toContainText(text);
    }
    await card.getByRole('button', { name: game.conditions.title }).tap();
    await expect(outcome.getByText('Саша · легионер', { exact: true })).toHaveCount(2);
    await expect(outcome).not.toContainText('Дима');
    const original = page.getByRole('region', { name: 'Запись на момент старта' });
    await expect(original.locator('ul li')).toHaveText([...lineup!.main.slice(0, 7).map(p => p.displayName), 'Саша · легионер']);
    await expect(original.locator('ol li')).toHaveText(['Саша · легионер', 'Ира · легионер']);
    const saved = await detail();
    expect(saved.snapshot!.lineup).toEqual(lineup);
    expect(saved.game.result).toMatchObject({ score: 48.5, place: 3, totalTeams: 25, version: 3 });

    const other = await browser.newPage({ hasTouch: true, ignoreHTTPSErrors: true });
    await openApp(other, backend.url, dima, a.key);
    await archive(other);
    await edit(other);
    await edit(page);
    await score(page).fill('49');
    await score(other).fill('50');
    const response = (p: Page) => p.waitForResponse(r => r.url().endsWith(a1 + '/result') && r.request().method() === 'PUT');
    const [left, right] = await Promise.all([
      response(page), response(other), backend.race(game.gameId, () => Promise.all([save(page), save(other)])),
    ]);
    expect([left.status(), right.status()].sort()).toEqual([200, 409]);
    const loser = left.ok() ? other : page;
    const winnerScore = left.ok() ? 49 : 50;
    await expect(loser.getByText('Итоги изменились', { exact: false })).toBeVisible();
    await expect(score(loser)).toHaveValue(String(winnerScore));
    expect((await detail()).game.result).toEqual({ ...saved.game.result, score: winnerScore, version: 4, updatedAt: expect.any(String) });
    await Promise.all([a.close(), b.close(), other.close()]);
  });
