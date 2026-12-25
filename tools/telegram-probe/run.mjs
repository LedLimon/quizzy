import { startMock } from "./mock.mjs";
import {
  appLink, callbackUpdate, fixtureChats, fixtureUsers, handleCallback,
  makeGames, modes, publish, reminder, schedule,
} from "./scenario.mjs";

function botApi(baseUrl) {
  return async (method, body) => {
    let response;
    let result;
    try {
      response = await fetch(`${baseUrl}/${method}`, {
        method: "POST",
        redirect: "error",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
        signal: AbortSignal.timeout(30_000),
      });
      result = await response.json();
    } catch {
      // The URL and fetch errors can contain the bot token.
      throw new Error(`${method}: не удалось получить JSON-ответ Bot API.`);
    }
    if (!response.ok || !result.ok) {
      throw new Error(`${method}: Bot API вернул HTTP ${response.status}.`);
    }
    return result.result;
  };
}

async function runExample(count, mode) {
  const games = makeGames(count);
  const url = appLink("quizzy_fixture_bot", "probe");
  const view = schedule(mode, games, url);
  const mock = await startMock();
  try {
    const api = botApi(mock.baseUrl);
    const chatId = fixtureChats.north;
    const message = await publish(api, chatId, mode, view);
    const gameId = games[0].id;
    const updates = [
      callbackUpdate(1, message, fixtureUsers.player, `j:${gameId}`),
      callbackUpdate(2, message, fixtureUsers.reserve, `j:${gameId}`),
      callbackUpdate(3, message, fixtureUsers.player, `l:${gameId}`),
    ];
    for (const update of updates) {
      await handleCallback(api, update.callback_query, chatId, message.message_id, mode, games, url);
      if (update.update_id === 2) await api("sendMessage", reminder(chatId, games[0]));
    }
    console.log(JSON.stringify({
      count, mode, fullLength: view.fullLength, length: view.length, compact: view.compact,
      sendBodyBytes: Buffer.byteLength(JSON.stringify(mock.calls[0].body)),
      updates, calls: mock.calls,
    }, null, 2));
  } finally {
    mock.server.close();
  }
}

async function liveApi() {
  const token = process.env.QUIZZY_PROBE_BOT_TOKEN;
  if (!/^\d+:[A-Za-z0-9_-]+$/.test(token ?? "")) {
    throw new Error("Для ручной проверки нужен токен тестового бота в QUIZZY_PROBE_BOT_TOKEN.");
  }
  const api = botApi(`https://api.telegram.org/bot${token}`);
  const webhook = await api("getWebhookInfo", {});
  if (webhook.url) throw new Error("У тестового бота уже есть webhook. Для прогона нужен выделенный бот без webhook.");
  return api;
}

async function* updates(api) {
  let offset = 0;
  while (true) {
    const batch = await api("getUpdates", {
      offset, timeout: 20, allowed_updates: ["message", "callback_query"],
    });
    for (const update of batch) {
      offset = update.update_id + 1;
      yield update;
    }
  }
}

async function discover() {
  const api = await liveApi();
  const bot = await api("getMe", {});
  const command = `/quizzy_probe_chat@${bot.username}`;
  const started = Math.floor(Date.now() / 1000);
  console.log(`Отправьте ${command} из учётной записи администратора в тестовой группе.`);
  for await (const { message } of updates(api)) {
    if (message?.date >= started && ["group", "supergroup"].includes(message.chat.type)
        && message.text === command) {
      console.log(`ID тестовой группы: ${message.chat.id}`);
      return;
    }
  }
}

async function runLive(chatId, app, count, mode) {
  if (!Number.isSafeInteger(chatId) || chatId >= 0) throw new Error("Укажите числовой ID тестовой группы.");
  const games = makeGames(count);
  const api = await liveApi();
  const bot = await api("getMe", {});
  const chat = await api("getChat", { chat_id: chatId });
  if (!["group", "supergroup"].includes(chat.type)) throw new Error("Прогон доступен только для тестовой группы.");
  const url = appLink(bot.username, app);
  const view = schedule(mode, games, url);
  const pinned = await publish(api, chatId, mode, view);
  console.log(`Закреп ${pinned.message_id} · ${mode} · игр: ${count} · длина: ${view.length}/${view.fullLength}`);
  const command = `/quizzy_probe_reminder@${bot.username}`;
  console.log(`После записи в первую игру отправьте ${command} в тестовой группе для проверки упоминания.`);
  for await (const { callback_query: query, message } of updates(api)) {
    if (query?.message?.chat.id === chatId) {
      const edited = await handleCallback(api, query, chatId, pinned.message_id, mode, games, url);
      if (edited) console.log(`Отредактировано сообщение ${edited.message_id}`);
    }
    if (message?.chat.id === chatId && message.message_id > pinned.message_id && message.text === command) {
      await api("sendMessage", reminder(chatId, games[0]));
    }
  }
}

async function main([command, ...args]) {
  const [count, mode] = args.slice(-2);
  if (command === "example" && args.length === 2 && modes.includes(mode)) {
    await runExample(Number(count), mode);
  } else if (command === "mock" && args.length === 0) {
    const mock = await startMock(8766);
    console.log(mock.baseUrl);
  } else if (command === "discover" && args.length === 0) {
    await discover();
  } else if (command === "live" && args.length === 4 && modes.includes(mode)) {
    await runLive(Number(args[0]), args[1], Number(count), mode);
  } else {
    throw new Error("Команды: example <2|7|14> <rich|text>, mock, discover, live <chat_id> <app> <2|7|14> <rich|text>.");
  }
}

try {
  await main(process.argv.slice(2));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
