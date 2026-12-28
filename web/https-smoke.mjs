import assert from 'node:assert/strict';
import { createHash, createHmac, randomUUID, X509Certificate } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { request } from 'node:https';
import { chromium } from '@playwright/test';

const [, , port, cert] = process.argv;
assert.match(port, /^\d{4,5}$/);
const origin = 'https://127.0.0.1:' + port;
const ca = readFileSync(cert);

function check(path, status, headers = {}, body) {
  return new Promise((resolve, reject) => {
    const req = request(origin + path, { ca, headers, method: body ? 'POST' : 'GET' }, res => {
      res.resume();
      if (res.statusCode === status) resolve();
      else reject(new Error(`${path}: expected ${status}, got ${res.statusCode}`));
    });
    req.on('error', reject);
    req.setTimeout(5000, () => req.destroy(new Error('timeout')));
    req.end(body);
  });
}

for (const path of ['/healthz', '/metrics', '/debug/pprof/', '/admin', '/.env', '/telegram/webhook/']) {
  await check(path, 404);
}
await check('/api/v1/me', 401);
await check('/telegram/webhook', 405);
const update = '{"update_id":4400}';
await check('/telegram/webhook', 403, {}, update);
await check('/telegram/webhook', 403, { 'X-Telegram-Bot-Api-Secret-Token': 'wrong' }, update);
await check('/telegram/webhook', 200, {
  'X-Telegram-Bot-Api-Secret-Token': 'synthetic_webhook_only',
  'X-Forwarded-Proto': 'http',
}, update);

// Sign a synthetic launch. Exercise the real session endpoints, including logout.
const fields = new URLSearchParams({
  auth_date: String(Math.floor(Date.now() / 1000)),
  query_id: randomUUID(),
  user: JSON.stringify({ id: 4401, first_name: 'Тест' }),
});
const key = createHmac('sha256', 'WebAppData').update('4400:synthetic-only').digest();
const payload = [...fields].map(([k, v]) => k + '=' + v).join('\n');
fields.set('hash', createHmac('sha256', key).update(payload).digest('hex'));
const spki = new X509Certificate(ca).publicKey.export({ format: 'der', type: 'spki' });
const pin = createHash('sha256').update(spki).digest('base64');
const browser = await chromium.launch({ args: ['--ignore-certificate-errors-spki-list=' + pin] });
try {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  page.setDefaultTimeout(10000);
  await page.route('**/*', route => new URL(route.request().url()).origin === origin
    ? route.continue() : route.abort());
  await page.goto(origin);
  await page.getByText(/Откройте Quizzy в Telegram/).waitFor();
  await page.addInitScript(initData => {
    window.Telegram = { WebApp: { initData, ready() {} } };
  }, fields.toString().replace('4401', '4402'));
  await page.reload();
  await page.getByText(/Не удалось подтвердить вход/).waitFor();
  await page.evaluate(initData => { window.Telegram.WebApp.initData = initData; }, fields.toString());
  await page.getByRole('button', { name: 'Войти снова' }).click();
  await page.getByRole('heading', { name: 'Как подключиться' }).waitFor();
  const cookie = (await page.context().cookies()).find(c => c.name === 'quizzy_session');
  assert.ok(cookie?.secure && cookie.httpOnly);
  await page.getByRole('button', { name: 'Выйти' }).click();
  await page.getByText('Вы вышли из Quizzy').waitFor();
  await check('/api/v1/me', 401, { Cookie: 'quizzy_session=' + cookie.value });
  console.log('HTTPS, protected routes, webhook, mobile Chromium login and logout OK');
} finally {
  await browser.close();
}
