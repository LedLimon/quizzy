import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { runInNewContext } from "node:vm";
import { startMock } from "./mock.mjs";
import { serveMiniApp } from "./serve.mjs";
import {
  appLink, callbackUpdate, fixtureChats, fixtureUsers, gameCounts, handleCallback,
  makeGames, modes, publish, reminder, schedule, teamKey,
} from "./scenario.mjs";

async function post(mock, method, body) {
  const response = await fetch(`${mock.baseUrl}/${method}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  return response.json();
}

for (const count of gameCounts) {
  for (const mode of modes) {
    test(`${count} игр · ${mode} · кнопки, startapp, правки, личный ответ и упоминание`, async t => {
      const mock = await startMock();
      t.after(() => mock.server.close());
      const chatId = fixtureChats.north;
      const { player, reserve } = fixtureUsers;
      const games = makeGames(count);
      const url = appLink("quizzy_fixture_bot", "probe");
      const view = schedule(mode, games, url);
      const api = async (method, body) => {
        const result = await post(mock, method, body);
        assert.equal(result.ok, true, JSON.stringify(result));
        return result.result;
      };
      const message = await publish(api, chatId, mode, view);
      const blocks = message.rich_message?.blocks;
      const rows = blocks
        ? blocks.filter(block => block.type === "buttons").map(block => block.buttons)
        : message.reply_markup.inline_keyboard;
      assert.equal(rows.length, count + 1);
      assert.equal(view.compact, mode === "text" && count === 14);
      assert.ok(view.length <= (mode === "text" ? 4096 : 32768));

      const dateCounts = new Map();
      for (const [index, game] of games.entries()) {
        const line = blocks ? blocks[1 + 2 * index].text : message.text;
        assert.ok(line.includes(`${game.date} ${game.time} · ${game.shortTitle}`));
        if (blocks) assert.equal(blocks[2 + 2 * index].type, "buttons");
        dateCounts.set(game.date, (dateCounts.get(game.date) ?? 0) + 1);
        const row = rows[index];
        assert.deepEqual(row.map(button => button.callback_data), [`j:${game.id}`, `l:${game.id}`]);
        for (const button of row) {
          assert.ok(Buffer.byteLength(button.callback_data) <= 64);
          if (mode === "text") assert.ok(button.text.includes(`${game.time} ${game.shortTitle}`));
        }
      }
      if (count === 14) assert.deepEqual([...dateCounts.values()], [2, 2, 2, 2, 2, 2, 2]);
      const [link] = rows.at(-1);
      assert.deepEqual(Object.keys(link), ["text", "url"]);
      const launch = new URL(link.url);
      assert.equal(launch.origin, "https://t.me");
      assert.equal(launch.pathname, "/quizzy_fixture_bot/probe");
      assert.equal(launch.searchParams.get("startapp"), teamKey);

      const [join, leave] = rows[0].map(button => button.callback_data);
      const click = async (id, user, data, source = message) => {
        const update = callbackUpdate(id, source, user, data);
        await handleCallback(api, update.callback_query, chatId, message.message_id, mode, games, url);
      };
      const key = `${chatId}:${message.message_id}`;
      const firstLine = () => {
        const current = mock.messages.get(key);
        return current.rich_message?.blocks[1].text ?? current.text;
      };
      await click(1, player, join);
      assert.ok(firstLine().includes("6/6"));
      assert.equal(mock.messages.size, 1);
      await click(2, player, join);
      await click(3, reserve, join);
      assert.ok(firstLine().includes("6/6 · резерв: 1"));
      await click(4, player, leave, { ...message, message_id: message.message_id + 1 });

      assert.equal(player.username, undefined);
      const notification = reminder(chatId, games[0]);
      assert.match(notification.text, /<a href="tg:\/\/user\?id=2001">Игрок &lt;А&gt;<\/a>/);
      assert.match(notification.text, /Гость &amp; команда/);
      assert.doesNotMatch(notification.text, /2002|Игрок Б/);
      assert.equal(notification.parse_mode, "HTML");
      await api("sendMessage", notification);

      await click(5, player, leave);
      assert.ok(firstLine().includes("6/6"));
      assert.ok(!firstLine().includes("резерв: 1"));
      await click(6, reserve, leave);
      assert.ok(firstLine().includes("5/6"));
      assert.equal(mock.messages.get(key).message_id, message.message_id);
      assert.equal(mock.pins.get(chatId), message.message_id);
      const edits = mock.calls.filter(call => call.method === "editMessageText").map(call => call.body);
      assert.equal(edits.length, 4);
      assert.ok(edits.every(edit => edit.chat_id === chatId && edit.message_id === message.message_id));
      assert.equal(mock.calls.filter(call => call.method === "pinChatMessage").length, 1);
      assert.equal(mock.calls.filter(call => call.method.startsWith("send")).length, 2);
      const answers = mock.calls.filter(call => call.method === "answerCallbackQuery").map(call => call.body);
      assert.deepEqual(answers, [
        { callback_query_id: "1", text: "Вы в составе." },
        { callback_query_id: "2", text: "Вы уже записаны." },
        { callback_query_id: "3", text: "Вы в резерве." },
        { callback_query_id: "4", text: "Кнопка устарела. Откройте текущий закреп." },
        { callback_query_id: "5", text: "Вы вышли из игры." },
        { callback_query_id: "6", text: "Вы вышли из игры." },
      ]);
      assert.equal((await post(mock, "sendMessage", { chat_id: player.id, text: "ЛС" })).error_code, 403);
    });
  }
}

test("предпросмотр отклоняет список, который не помещается после сокращения", () => {
  const games = makeGames(14);
  games[0].shortTitle = "А".repeat(4096);
  assert.throws(() => schedule("text", games, appLink("quizzy_fixture_bot", "probe")), /Уменьшите период/);
});

test("mock изолирует сообщения по чатам и отклоняет callback длиннее 64 байт", async t => {
  const mock = await startMock();
  t.after(() => mock.server.close());
  const chatId = fixtureChats.north;
  const message = (await post(mock, "sendMessage", { chat_id: chatId, text: "Север" })).result;
  const unchanged = await post(mock, "editMessageText", {
    chat_id: chatId, message_id: message.message_id, text: "Север",
  });
  assert.equal(unchanged.description, "message is not modified");
  const wrongChat = await post(mock, "editMessageText", {
    chat_id: fixtureChats.bridges, message_id: message.message_id, text: "Мосты",
  });
  assert.equal(wrongChat.ok, false);
  assert.equal(mock.messages.get(`${chatId}:${message.message_id}`).text, "Север");
  const invalid = await post(mock, "sendMessage", {
    chat_id: chatId,
    text: "Кнопка",
    reply_markup: { inline_keyboard: [[{ text: "Записаться", callback_data: "я".repeat(33) }]] },
  });
  assert.equal(invalid.error_code, 400);
});

test("Mini App показывает запуск и startapp, сохраняя initData в клиенте", async () => {
  const code = await readFile(new URL("./mini-app/app.js", import.meta.url), "utf8");
  const nodes = new Map();
  const calls = [];
  let ready = false;
  const context = {
    window: { Telegram: { WebApp: {
      platform: "android", version: "9.0", initData: "PRIVATE_DATA",
      initDataUnsafe: { start_param: teamKey }, ready: () => { ready = true; },
    } } },
    location: { search: `?tgWebAppStartParam=${teamKey}` },
    URLSearchParams,
    document: { getElementById: id => {
      if (!nodes.has(id)) nodes.set(id, {});
      return nodes.get(id);
    } },
    fetch: async (url, options) => {
      calls.push({ url, method: options?.method });
      return { ok: true, json: async () => ({ received: true }) };
    },
  };
  runInNewContext(code, context);
  await nodes.get("check-cookie").onclick();
  assert.equal(ready, true);
  assert.equal(nodes.get("client").textContent, "android · Web App API 9.0");
  assert.equal(nodes.get("launch").textContent, "Данные запуска получены");
  assert.equal(nodes.get("start").textContent, "Получен ожидаемый ключ");
  assert.equal(nodes.get("query-start").textContent, "Получен ожидаемый ключ");
  assert.equal(nodes.get("cookie").textContent, "Сервер получил cookie");
  assert.deepEqual(calls, [
    { url: "/cookie", method: undefined },
    { url: "/cookie", method: "POST" },
    { url: "/cookie", method: undefined },
  ]);
  assert.doesNotMatch(JSON.stringify([...nodes.values(), ...calls]), /PRIVATE_DATA/);
});

test("сервер Mini App раздаёт только страницу, скрипт и проверку cookie", async t => {
  const server = await serveMiniApp(0);
  t.after(() => server.close());
  const url = `http://127.0.0.1:${server.address().port}`;
  const page = await fetch(url);
  assert.equal(page.status, 200);
  assert.match(await page.text(), /<script defer src="\/app\.js"><\/script>/);
  assert.equal((await fetch(`${url}/app.js`)).status, 200);
  assert.equal((await fetch(`${url}/botprobe/sendMessage`, { method: "POST" })).status, 404);
  assert.equal((await fetch(`${url}/.env`)).status, 404);

  const issue = await fetch(`${url}/cookie`, { method: "POST" });
  assert.equal(issue.status, 204);
  const cookie = issue.headers.get("set-cookie");
  assert.match(cookie, /^__Host-quizzy_probe=1; Path=\/; Secure; HttpOnly; SameSite=Lax; Max-Age=900$/);
  const check = async headers => (await fetch(`${url}/cookie`, { headers })).json();
  assert.deepEqual(await check({}), { received: false });
  assert.deepEqual(await check({ Cookie: cookie.split(";")[0] }), { received: true });
});
