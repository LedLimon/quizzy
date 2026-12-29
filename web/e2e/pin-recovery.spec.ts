import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import { csrfToken, me, mockTelegram } from './telegram';
import preview from '../../contracts/examples/legacy-preview.json' with { type: 'json' };
import published from '../../contracts/examples/published.json' with { type: 'json' };

const team = me.teams[0];
const root = '/api/v1/teams/' + team.teamId;
const review = { jobId: '00000000-0000-4000-8000-000000000057', attempt: 2 };
const button = (page: Page, name: RegExp) => page.getByRole('dialog').getByRole('button', { name });
const number = (page: Page) => page.getByLabel(/Номер найденного сообщения/);

async function open(page: Page, scenario: 'success' | 'stale' | 'moved' | 'timeout' | 'missing') {
  await page.clock.setFixedTime(new Date('2026-12-22T06:00:00Z'));
  await mockTelegram(page);
  const writes: { key: string; body: unknown }[] = [];
  let current = review;
  let accepted = false;
  await page.route('**' + root + '/**', route => {
    const req = route.request();
    switch (new URL(req.url()).pathname.slice(root.length)) {
      case '/settings': return route.fulfill({ json: {
        timeZone: team.timeZone, version: 1, pin: accepted
          ? { ...published.pin, status: 'DELIVERED', renderedRevision: published.pin.scheduleRevision }
          : { ...published.pin, status: 'UNKNOWN', review: scenario === 'missing' ? undefined : current },
      } });
      case '/manage/games': return route.fulfill({ json: { items: preview.games } });
      case '/pin/repair':
        expect(req.method()).toBe('POST');
        expect(req.headers()['x-csrf-token']).toBe(csrfToken);
        writes.push({ key: req.headers()['idempotency-key'], body: req.postDataJSON() });
        if (writes.length === 1 && scenario === 'timeout') return route.abort('timedout');
        if (writes.length === 1 && (scenario === 'stale' || scenario === 'moved')) {
          current = scenario === 'moved'
            ? { ...review, jobId: '00000000-0000-4000-8000-000000000058' }
            : { ...review, attempt: review.attempt + 1 };
          return route.fulfill({ status: 409, json: {
            code: 'INVALID_STATE', message: 'Проверьте доставку', fieldErrors: [], requestId: team.teamId,
          } });
        }
        accepted = true;
        return route.fulfill({ status: 202, json: published.pin });
      default: return route.abort();
    }
  });
  await page.goto('/');
  await page.getByRole('button', { name: 'Все игры', exact: true }).tap();
  await page.getByRole('button', { name: 'Управление', exact: true }).tap();
  await expect(page.getByRole('dialog')).toContainText('Доставка не подтверждена');
  return writes;
}

test('найденное сообщение требует правильный номер и проверенную попытку', async ({ page }) => {
  const writes = await open(page, 'success');
  const found = button(page, /Сообщение найдено/);
  await expect(found).toBeDisabled();
  for (const bad of ['0', '1.2', '1e3', '9007199254740992']) {
    await number(page).fill(bad);
    await expect(found).toBeDisabled();
    await expect(button(page, /Проверил, сообщения нет/)).toBeDisabled();
  }
  await number(page).fill('184');
  await found.tap();
  await expect(page.getByRole('dialog')).toContainText('обновляем закреп');
  await expect(page.getByRole('dialog')).not.toContainText('Закреп в чате');
  await button(page, /Проверить доставку/).tap();
  await expect(page.getByRole('dialog')).toContainText('Закреп в чате');
  expect(writes.map(w => w.body)).toEqual([{ ...review, decision: 'FOUND', messageId: 184 }]);
});

test('при переезде чата номер сообщения сбрасывается даже при прежнем номере попытки', async ({ page }) => {
  const writes = await open(page, 'moved');
  await number(page).fill('53');
  await button(page, /Сообщение найдено/).tap();
  await expect(page.getByRole('dialog').getByRole('alert')).toContainText('Статус доставки закрепа изменился');
  await expect(number(page)).toHaveValue('');
  await expect(button(page, /Сообщение найдено/)).toBeDisabled();
  await number(page).fill('91');
  await button(page, /Сообщение найдено/).tap();
  await expect(page.getByRole('dialog')).toContainText('обновляем закреп');
  expect(writes.map(w => w.body)).toEqual([
    { ...review, decision: 'FOUND', messageId: 53 },
    { ...review, jobId: '00000000-0000-4000-8000-000000000058', decision: 'FOUND', messageId: 91 },
  ]);
});

test('проверенное отсутствие и потеря ответа сохраняют ключ и попытку', async ({ page }) => {
  const writes = await open(page, 'timeout');
  await button(page, /Проверил, сообщения нет/).tap();
  await button(page, /Повторить запрос/).tap();
  await expect(page.getByRole('dialog')).toContainText('обновляем закреп');
  expect(writes).toHaveLength(2);
  expect(writes[0].key).toBeTruthy();
  expect(writes[0].body).toEqual({ ...review, decision: 'ABSENT' });
  expect(writes[1]).toEqual(writes[0]);
});

test('409 обновляет только доставку и требует новой проверки', async ({ page }) => {
  const writes = await open(page, 'stale');
  await button(page, /Следующая/).tap();
  const draft = page.getByRole('dialog').getByRole('checkbox');
  await draft.check();
  await number(page).fill('73');
  await button(page, /Сообщение найдено/).tap();
  const alert = page.getByRole('dialog').getByRole('alert');
  await expect(alert).toContainText('Статус доставки закрепа изменился');
  await expect(alert).not.toContainText('предпросмотр');
  await expect(draft).toBeChecked();
  await expect(number(page)).toHaveValue('');
  expect(writes).toHaveLength(1);
  await button(page, /Проверил, сообщения нет/).tap();
  await expect(page.getByRole('dialog')).toContainText('обновляем закреп');
  expect(writes[1].body).toEqual({ ...review, attempt: review.attempt + 1, decision: 'ABSENT' });
  expect(writes[1].key).not.toBe(writes[0].key);
});

test('без идентификатора попытки доступна только проверка доставки', async ({ page }) => {
  const writes = await open(page, 'missing');
  await expect(button(page, /Проверить доставку/)).toBeEnabled();
  await expect(button(page, /Повторить доставку|Сообщение найдено/)).toHaveCount(0);
  expect(writes).toHaveLength(0);
});
