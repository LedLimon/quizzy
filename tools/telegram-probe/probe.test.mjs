import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { runInNewContext } from "node:vm";
import { startProbeMock } from "./mock.mjs";
import { serveMiniApp } from "./serve.mjs";
import {
  appLink, callbackUpdate, createSession, fixtureChats, fixtureUsers, gameCounts,
  makeGames, makeOversizedGames, modes, reminder, teamKey,
} from "./scenario.mjs";

async function post(mock, method, body) {
  const response = await fetch(`${mock.baseUrl}/${method}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  return response.json();
}

const chatId = fixtureChats.north;
const url = appLink("quizzy_fixture_bot", "probe");

async function setup(t, mode) {
  const mock = await startProbeMock();
  t.after(() => mock.server.close());
  const api = async (method, body) => {
    const result = await post(mock, method, body);
    assert.equal(result.ok, true, JSON.stringify(result));
    return result.result;
  };
  return { mock, session: createSession(api, chatId, mode, url) };
}

function buttonRows(message) {
  return message.rich_message?.blocks.filter(block => block.type === "buttons").map(block => block.buttons)
    ?? message.reply_markup.inline_keyboard;
}

for (const count of gameCounts) {
  for (const mode of modes) {
    test(`${count} игр · ${mode} · один пост, кнопки, startapp, ответ без Start и упоминание`, async t => {
      const { mock, session } = await setup(t, mode);
      const { player, reserve } = fixtureUsers;
      const games = makeGames(count);
      const { message, view } = await session.send(games);
      const blocks = message.rich_message?.blocks;
      const rows = buttonRows(message);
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
      const click = (id, user, data, source = message) =>
        session.click(callbackUpdate(id, source, user, data).callback_query);
      const key = `${chatId}:${message.message_id}`;
      const firstLine = () => {
        const current = mock.messages.get(key);
        return current.rich_message?.blocks[1].text ?? current.text;
      };
      await click(1, player, join);
      assert.ok(firstLine().includes("6/6"));
      assert.equal(mock.messages.size, 1);
      await click(2, player, join);
      const repeated = callbackUpdate(20, message, player, join);
      await session.click(repeated.callback_query);
      await session.click(repeated.callback_query);
      await click(3, reserve, join);
      assert.ok(firstLine().includes("6/6 · резерв: 1"));
      await click(4, player, leave, { ...message, message_id: message.message_id + 1 });
      await click(40, player, leave, { ...message, chat: { id: fixtureChats.bridges } });
      assert.deepEqual(games[0].players, [player, reserve]);

      assert.equal(player.username, undefined);
      const notification = reminder(chatId, games[0]);
      assert.match(notification.text, /<a href="tg:\/\/user\?id=2001">Игрок &lt;А&gt;<\/a>/);
      assert.match(notification.text, /Саша &amp; команда · легионер/);
      assert.doesNotMatch(notification.text, /2002|Игрок Б/);
      assert.equal(notification.parse_mode, "HTML");
      assert.equal(notification.chat_id, chatId);

      await click(5, player, leave);
      assert.ok(firstLine().includes("6/6"));
      assert.ok(!firstLine().includes("резерв: 1"));
      await click(6, reserve, leave);
      await click(7, reserve, leave);
      assert.ok(firstLine().includes("5/6"));
      assert.equal(mock.messages.get(key).message_id, message.message_id);
      assert.ok(mock.calls.every(({ method }) => !/^(un)?pin/.test(method)));
      assert.equal(mock.messages.size, 1);
      const edits = mock.calls.filter(call => call.method === "editMessageText").map(call => call.body);
      assert.equal(edits.length, 4);
      assert.ok(edits.every(edit => edit.chat_id === chatId && edit.message_id === message.message_id));
      for (const edit of edits) assert.deepEqual(buttonRows(edit), rows);
      const methods = mock.calls.map(call => call.method);
      assert.equal(methods[0], mode === "rich" ? "sendRichMessage" : "sendMessage");
      assert.ok(methods.slice(1).every(method => ["editMessageText", "answerCallbackQuery"].includes(method)));
      const answers = mock.calls.filter(call => call.method === "answerCallbackQuery").map(call => call.body);
      assert.deepEqual(answers, [
        { callback_query_id: "1", text: "Вы в составе." },
        { callback_query_id: "2", text: "Вы уже записаны." },
        { callback_query_id: "20", text: "Вы уже записаны." },
        { callback_query_id: "20", text: "Вы уже записаны." },
        { callback_query_id: "3", text: "Вы в резерве." },
        { callback_query_id: "4", text: "Кнопка устарела. Откройте расписание в Mini App." },
        { callback_query_id: "40", text: "Кнопка устарела. Откройте расписание в Mini App." },
        { callback_query_id: "5", text: "Вы вышли из игры." },
        { callback_query_id: "6", text: "Вы вышли из игры." },
        { callback_query_id: "7", text: "У вас нет записи." },
      ]);
    });
  }
}

for (const mode of modes) {
  test(`${mode} · переполнение после сокращения останавливает отправку`, async t => {
    const { mock, session } = await setup(t, mode);
    await assert.rejects(session.send(makeOversizedGames()), /Выберите меньше игр/);
    assert.deepEqual(mock.calls, []);
  });

  test(`${mode} · кнопки двух подборок меняют только своё сообщение`, async t => {
    const { mock, session } = await setup(t, mode);
    const first = (await session.send(makeGames(2))).message;
    const second = (await session.send(makeGames(7))).message;
    assert.notEqual(first.message_id, second.message_id);
    for (const [index, source] of [second, first].entries()) {
      const data = buttonRows(source)[0][0].callback_data;
      const edited = await session.click(callbackUpdate(index, source, fixtureUsers.player, data).callback_query);
      assert.equal(edited.message_id, source.message_id);
      assert.match(edited.rich_message?.blocks[1].text ?? edited.text, /6\/6/);
      if (index === 0) assert.deepEqual(mock.messages.get(`${chatId}:${first.message_id}`), first);
    }
    assert.equal(mock.messages.size, 2);
  });
}

test("имитация для проверки клиентов запрещает закрепление, открепление и ЛС без Start", async t => {
  const { mock } = await setup(t, "text");
  const message = (await post(mock, "sendMessage", { chat_id: chatId, text: "Проверка" })).result;
  for (const method of ["pinChatMessage", "unpinChatMessage", "unpinAllChatMessages"]) {
    assert.equal((await post(mock, method, { chat_id: chatId, message_id: message.message_id })).error_code, 403);
  }
  assert.deepEqual([...mock.messages.values()], [message]);
  assert.equal((await post(mock, "sendMessage", { chat_id: fixtureUsers.player.id, text: "ЛС" })).error_code, 403);
});

test("mock изолирует сообщения по чатам и отклоняет callback длиннее 64 байт", async t => {
  const mock = await startProbeMock();
  t.after(() => mock.server.close());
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
