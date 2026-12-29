export const gameCounts = [2, 7, 14];
export const modes = ["rich", "text"];
export const teamKey = "probe-team-a";
export const fixtureChats = { north: -1000000000201, bridges: -1000000000202 };
export const fixtureUsers = {
  player: { id: 2001, is_bot: false, first_name: "Игрок <А>" },
  reserve: { id: 2002, is_bot: false, first_name: "Игрок Б" },
};

const textLimit = 4096;
const richTextLimit = 32768;
const richBlockLimit = 500;
const heading = "Проверка Quizzy · Расписание";
const guest = "Саша & команда";

export function makeGames(count) {
  if (!gameCounts.includes(count)) throw new Error("Укажите 2, 7 или 14 игр.");
  return Array.from({ length: count }, (_, index) => {
    const number = index + 1;
    const day = count === 14 ? Math.floor(index / 2) + 1 : number;
    const shortTitle = `Квиз ${number}`;
    return {
      id: number.toString(16).padStart(32, "0"),
      date: `${String(day).padStart(2, "0")}.06`,
      time: count === 14 && index % 2 === 1 ? "21:00" : "18:30",
      shortTitle,
      title: `${shortTitle} · «Длинное название для проверки переноса <раунда> & финала». `
        + "Тематическая игра с дополнительными музыкальными, визуальными и логическими турами. ".repeat(2),
      venue: "Зал «Северный» · Учебная набережная, 21, третий этаж",
      players: [],
      occupied: 5,
      capacity: 6,
    };
  });
}

export function makeOversizedGames() {
  const games = makeGames(14);
  const title = "А".repeat(richTextLimit);
  games[0] = { ...games[0], title, shortTitle: title };
  return games;
}

export function appLink(bot, app, key = teamKey) {
  if (!/^[a-z\d_]{5,32}$/i.test(bot) || !/^[a-z\d_]{3,30}$/i.test(app)
      || !/^[a-z\d_-]{1,64}$/i.test(key)) {
    throw new Error("Проверьте username бота, короткое имя Mini App и ключ команды.");
  }
  return `https://t.me/${bot}/${app}?startapp=${key}`;
}

function gameLine(game, compact) {
  const total = game.players.length + game.occupied;
  const main = Math.min(total, game.capacity);
  const reserve = total - main;
  const seats = `${main}/${game.capacity}${reserve ? ` · резерв: ${reserve}` : ""}`;
  const when = `${game.date} ${game.time}`;
  if (compact) return `${when} · ${game.shortTitle} · ${seats}`;
  return `${when} · ${game.title}\n${game.venue} · ${seats}`;
}

function actionButtons(game, mode) {
  const label = `${game.date} ${game.time} ${game.shortTitle}`;
  const labels = mode === "rich" ? ["Записаться", "Выйти"] : [`${label} +`, `${label} −`];
  return [
    { text: labels[0], callback_data: `j:${game.id}` },
    { text: labels[1], callback_data: `l:${game.id}` },
  ];
}

export function schedule(mode, games, url) {
  const fullLines = games.map(game => gameLine(game, false));
  const measure = lines => [heading, ...lines].join("\n\n").length;
  const limit = mode === "rich" ? richTextLimit : textLimit;
  const fullLength = measure(fullLines);
  const compact = fullLength > limit;
  const lines = compact ? games.map(game => gameLine(game, true)) : fullLines;
  const length = measure(lines);
  if (length > limit || (mode === "rich" && 2 * games.length + 2 > richBlockLimit)) {
    throw new Error("Подборка не помещается в одно сообщение. Выберите меньше игр и повторите предпросмотр.");
  }

  const appButton = [{ text: "Открыть расписание", url }];
  const rows = games.map(game => actionButtons(game, mode));
  const paragraph = text => ({ type: "paragraph", text });
  const buttons = row => ({ type: "buttons", buttons: row });
  const payload = mode === "rich"
    ? { rich_message: { blocks: [
      paragraph(heading),
      ...lines.flatMap((line, index) => [paragraph(line), buttons(rows[index])]),
      buttons(appButton),
    ] } }
    : { text: [heading, ...lines].join("\n\n"), reply_markup: { inline_keyboard: [...rows, appButton] } };
  return { payload, compact, length, fullLength };
}

function escapeHtml(text) {
  return text.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
}

export function reminder(chatId, game) {
  const main = game.players.slice(0, game.capacity - game.occupied);
  const mentions = main.map(user => `<a href="tg://user?id=${user.id}">${escapeHtml(user.first_name)}</a>`);
  return {
    chat_id: chatId,
    parse_mode: "HTML",
    text: `Напоминание · ${game.shortTitle}\nВ составе: ${[...mentions, escapeHtml(guest) + " · легионер"].join(", ")}`,
  };
}

export async function publish(api, chatId, mode, view) {
  const method = mode === "rich" ? "sendRichMessage" : "sendMessage";
  return api(method, { chat_id: chatId, ...view.payload });
}

export function createSession(api, chatId, mode, url) {
  const publications = new Map();
  return {
    async send(games) {
      const view = schedule(mode, games, url);
      const message = await publish(api, chatId, mode, view);
      publications.set(message.message_id, games);
      return { message, view };
    },
    click(query) {
      const messageId = query.message?.message_id;
      const games = publications.get(messageId) ?? [];
      return handleCallback(api, query, chatId, messageId, mode, games, url);
    },
  };
}

export async function handleCallback(api, query, chatId, messageId, mode, games, url) {
  const [action, gameId, extra] = (query.data ?? "").split(":");
  const game = games.find(candidate => candidate.id === gameId);
  const answer = text => api("answerCallbackQuery", { callback_query_id: query.id, text });
  if (query.message?.chat?.id !== chatId || query.message.message_id !== messageId
      || !game || extra !== undefined || !["j", "l"].includes(action)) {
    await answer("Кнопка устарела. Откройте расписание в Mini App.");
    return;
  }

  const index = game.players.findIndex(player => player.id === query.from.id);
  if (action === "j" && index >= 0) {
    await answer("Вы уже записаны.");
    return;
  }
  if (action === "l" && index < 0) {
    await answer("У вас нет записи.");
    return;
  }

  const nextPlayers = action === "j"
    ? [...game.players, query.from]
    : game.players.filter(player => player.id !== query.from.id);
  const nextGames = games.map(candidate => candidate === game ? { ...game, players: nextPlayers } : candidate);
  const nextView = schedule(mode, nextGames, url);

  const inReserve = game.occupied + nextPlayers.length > game.capacity;
  const text = action === "l" ? "Вы вышли из игры." : inReserve ? "Вы в резерве." : "Вы в составе.";
  game.players = nextPlayers;
  await answer(text);
  return api("editMessageText", { chat_id: chatId, message_id: messageId, ...nextView.payload });
}

export function callbackUpdate(updateId, message, user, data) {
  return {
    update_id: updateId,
    callback_query: {
      id: String(updateId),
      from: user,
      message,
      chat_instance: message.chat.id === fixtureChats.bridges ? "100000000000000002" : "100000000000000001",
      data,
    },
  };
}
