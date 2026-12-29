import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, rmdir, unlink } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { promisify } from 'node:util';
import { expect, test as base } from '@playwright/test';
import { startMock } from '../../tools/telegram-probe/mock.mjs';
import { fixtureChats } from '../../tools/telegram-probe/scenario.mjs';

const player = (id: number, first_name: string) => ({ id, first_name, is_bot: false });
export const dima = player(5000000003, 'Дима');
export const yulia = player(5000000007, 'Юля');
export const petya = player(5000000008, 'Петя');
const players = (start: number, count: number) =>
  Array.from({ length: count }, (_, n) => player(5000000000 + start + n, 'Игрок ' + (start + n)));

export const north = {
  id: fixtureChats.north, title: 'Север', type: 'supergroup',
  admin: player(5000000005, 'Гера'), captain: dima, players: [yulia, petya, ...players(10, 8)],
};
export const bridges = {
  id: fixtureChats.bridges, title: 'Мосты', type: 'supergroup',
  admin: player(5000000004, 'Ева'), captain: player(5000000006, 'Таня'),
  players: [dima, player(5000000009, 'Рома'), ...players(18, 6)],
};

export const bot = { id: 1001, is_bot: true, username: 'quizzy_fixture_bot', first_name: 'Quizzy' };
type Format = 'rich' | 'text';
type Button = { text: string; url?: string; callback_data?: string };
type Message = {
  message_id: number;
  chat: { id: number };
  text?: string;
  rich_message?: { blocks: {
    text?: string | (string | { type: 'bold'; text: string })[];
    buttons?: Button[];
    photo?: { type: 'photo'; media: string };
  }[] };
  reply_markup?: { inline_keyboard: Button[][] };
};
type Call = { method: string; body: {
  chat_id: number; message_id: number; text: string; callback_query_id: string;
} };

async function telegram() {
  const statuses = new Map<string, string>();
  let outage = false;
  let failures = 0;
  let webhook: { url: string; secret: string };
  const privateChats = new Set<number>();
  const mock = await startMock(0, {
    bot, privateChats,
    handle(method: string, body: { chat_id: number; user_id: number; url: string; secret_token: string }) {
      const team = [north, bridges].find(t => t.id === body.chat_id);
      switch (method) {
        case 'getMe':
          outage = false; // Only the newly started backend configures the bot again.
          return { ok: true, result: bot };
        case 'setWebhook':
          webhook = { url: body.url, secret: body.secret_token };
          return { ok: true, result: true };
        case 'getChat':
          if (team) return { ok: true, result: { id: team.id, title: team.title, type: team.type } };
          break;
        case 'getChatMember': {
          if (!team) break;
          const user = [bot, team.admin, team.captain, ...team.players].find(u => u.id === body.user_id);
          if (!user) return { ok: true, result: { user: { id: body.user_id }, status: 'left' } };
          const status = statuses.get(team.id + ':' + user.id) ??
            (user === bot || user === team.admin ? 'administrator' : 'member');
          return { ok: true, result: { user, status, can_pin_messages: false } };
        }
        case 'editMessageText':
          if (outage && team === north) {
            failures++;
            return { ok: false, error_code: 503, description: 'test outage' };
          }
      }
    },
  });
  return {
    server: mock.server, privateChats,
    port: new URL(mock.baseUrl).port,
    get webhook() { return webhook; },
    calls: mock.calls as Call[],
    setStatus(chat: number, user: number, status: string) {
      statuses.set(chat + ':' + user, status);
    },
    deletePost(message: Message) {
      expect(mock.messages.delete(message.chat.id + ':' + message.message_id)).toBe(true);
    },
    failEdits() { outage = true; },
    get failures() { return failures; },
    messagesIn(chat: number): Message[] {
      return [...mock.messages.values()].filter(m => m.chat.id === chat);
    },
    message(chat: number, id: number): Message | undefined {
      return mock.messages.get(`${chat}:${id}`);
    },
    invitation(chat: number, offerId: string): Message {
      const data = 'a:' + offerId.replaceAll('-', '');
      const messages: Message[] = [...mock.messages.values()];
      const offers = messages.filter(m => m.chat.id === chat &&
        m.reply_markup?.inline_keyboard.flat().some(b => b.callback_data === data));
      expect(offers).toHaveLength(1);
      return offers[0];
    },
    post(chat: number, id?: number) {
      // Only a publication has a Mini App button. Setup replies and
      // notifications can arrive in the same chat at any time.
      const posts: Message[] = [...mock.messages.values()];
      const message = posts.findLast(m => m.chat.id === chat && (id === undefined || m.message_id === id) &&
        (m.rich_message?.blocks.some(b => b.buttons?.some(button => button.url)) ||
          m.reply_markup?.inline_keyboard.flat().some(button => button.url)));
      if (!message) throw new Error(`Missing publication in chat ${chat}, message ${id ?? 'latest'}`);
      const blocks = message.rich_message?.blocks;
      const text = message.text ?? blocks!.map(b => Array.isArray(b.text)
        ? b.text.map(part => typeof part === 'string' ? part : part.text).join('') : b.text).join('\n');
      const buttons = message.reply_markup?.inline_keyboard.flat() ?? blocks!.flatMap(b => b.buttons ?? []);
      const key = new URL(buttons.find(b => b.url)!.url!).searchParams.get('startapp')!;
      expect(key).toBeTruthy();
      return { message, text, buttons, key };
    },
  };
}

async function compile(dir: string) {
  const cwd = resolve('../backend');
  const args = ['test', '-c', '-tags=e2e', '-o'];
  const pkg = './internal/e2e';
  const run = promisify(execFile);
  if (process.platform !== 'win32') {
    await run('go', [...args, join(dir, 'server'), pkg], { cwd });
    return join(dir, 'server');
  }
  // Cross-compile only. Testcontainers and Chromium run on the same host.
  await run('docker', [
    'run', '--rm', '--mount', `type=bind,source=${cwd},target=/src,readonly`,
    '--mount', `type=bind,source=${dir},target=/out`, '-w', '/src',
    '-v', 'quizzy-19-gomod:/go/pkg/mod', '-v', 'quizzy-19-gocache:/root/.cache/go-build',
    '-e', 'GOOS=windows', '-e', 'GOARCH=amd64', '-e', 'CGO_ENABLED=0', '-e', 'GOMAXPROCS=2',
    'golang:1.27.5-bookworm', 'go', ...args, '/out/server.exe', pkg,
  ]);
  return join(dir, 'server.exe');
}

export type Backend = {
  startedAt: Date;
  url: string;
  bot: Awaited<ReturnType<typeof telegram>>;
  webhook(data: object): Promise<void>;
  idle(): Promise<void>;
  timers(at: Date): Promise<void>;
  kickoff(gameId: string, minutes: number): Promise<void>;
  catalog(scenario: 'initial' | 'move' | 'revision' | 'missing' | 'empty' | 'broken'): Promise<void>;
  deadline(gameId: string): Promise<void>;
  verifySlots(gameId: string, previousStart?: string): Promise<void>;
  verifyRecovery(teamId: string): Promise<void>;
  finish(gameId: string): Promise<void>;
  race(gameId: string, act: () => Promise<unknown>): Promise<void>;
  pendingEdit(gameId: string): Promise<void>;
  restart(): Promise<void>;
  verifyPromotion(gameId: string): Promise<void>;
};

export const test = base.extend<{ backend: Backend; format: Format }, { binary: string }>({
  binary: [async ({}, use) => {
    const dir = await mkdtemp(join(tmpdir(), 'quizzy-e2e-'));
    const binary = await compile(dir);
    try {
      await use(binary);
    } finally {
      await unlink(binary);
      await rmdir(dir);
    }
  }, { scope: 'worker', timeout: 240_000 }],
  format: ['rich', { option: true }],
  backend: [async ({ binary, format, request }, use) => {
    const bot = await telegram();
    const startedAt = new Date();
    const server = spawn(binary, [], {
      env: {
        ...process.env, E2E_WEEK_NOW: startedAt.toISOString(), E2E_PIN_FORMAT: format, E2E_BOT_PORT: bot.port,
        // Ryuk runs in a Linux container even when the host uses a named pipe.
        ...(process.platform === 'win32' && { TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE: '/var/run/docker.sock' }),
      },
      windowsHide: true, stdio: ['pipe', 'pipe', 'inherit'],
    });
    const closed = once(server, 'close');
    const lines = createInterface({ input: server.stdout })[Symbol.asyncIterator]();
    async function read() {
      for (;;) {
        const { value, done } = await lines.next();
        if (done || value === 'FAIL') throw new Error('Go fixture failed, see its output above');
        if (value.startsWith('e2e ')) return value.slice(4);
        if (value !== 'PASS') console.log(value);
      }
    }
    async function command(command: string, reply: string) {
      server.stdin.write(command + '\n');
      expect(await read()).toBe(reply);
    }
    try {
      const url = await read();
      expect(url).toMatch(/^https:\/\/127\.0\.0\.1:\d+$/);
      await use({
        url, bot, startedAt,
        async webhook(data) {
          expect(bot.webhook.url).toBe(url + '/telegram/webhook');
          const response = await request.post(bot.webhook.url, {
            headers: { 'X-Telegram-Bot-Api-Secret-Token': bot.webhook.secret }, data, maxRedirects: 0,
          });
          expect(response.status()).toBe(200);
        },
        idle: () => command('idle', 'idle'),
        timers: at => command('timers ' + at.toISOString(), 'timers'),
        kickoff: (gameId, minutes) => command(`kickoff ${gameId} ${minutes}`, 'kickoff'),
        catalog: scenario => command('catalog ' + scenario, 'catalog'),
        deadline: gameId => command('deadline ' + gameId, 'deadline'),
        verifySlots: (gameId, previousStart) => command(['slots', gameId, previousStart].filter(Boolean).join(' '), 'slots'),
        verifyRecovery: teamId => command('recovered ' + teamId, 'recovered'),
        finish: gameId => command('finish ' + gameId, 'finished'),
        async race(gameId, act) {
          await command('race ' + gameId, 'locked');
          await act();
          expect(await read()).toBe('contended');
        },
        pendingEdit: gameId => command('pending ' + gameId, 'pending'),
        restart: () => command('restart ' + new URL(url).port, url),
        verifyPromotion: gameId => command('verify ' + gameId, 'verified'),
      });
    } finally {
      server.stdin.end();
      const [code] = await closed;
      bot.server.close();
      expect(code).toBe(0);
      expect(bot.calls.filter(c => /^(un)?pin/.test(c.method))).toEqual([]);
    }
  }, { timeout: 120_000 }],
});
