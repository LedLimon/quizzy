import { once } from "node:events";
import { createServer } from "node:http";
import { isDeepStrictEqual } from "node:util";

function validButtons(rows) {
  return rows.every(row => Array.isArray(row) && row.length > 0 && row.every(button => {
    if (typeof button?.text !== "string" || !button.text) return false;
    if (typeof button.url === "string" && button.callback_data === undefined) return true;
    if (typeof button.callback_data !== "string" || button.url !== undefined) return false;
    const bytes = Buffer.byteLength(button.callback_data);
    return bytes >= 1 && bytes <= 64;
  }));
}

function validContent(body, rich, files) {
  if (rich) {
    const blocks = body.rich_message?.blocks;
    return body.text === undefined && Array.isArray(blocks) && blocks.length > 0
      && blocks.length <= 500 && blocks.filter(b => b?.type === "photo").length <= 50 && blocks.every(block => {
        if (block?.type === "photo") {
          return block.photo?.type === "photo" && files.has(block.photo.media);
        }
        if (block?.type === "paragraph") {
          const parts = Array.isArray(block.text) ? block.text : [block.text];
          return parts.length > 0 && parts.every(p => typeof p === "string" ? p.length > 0 :
            p?.type === "bold" && typeof p.text === "string" && p.text.length > 0);
        }
        return block?.type === "buttons" && block.buttons?.length <= 8 && validButtons([block.buttons]);
      });
  }
  const rows = body.reply_markup?.inline_keyboard;
  return body.rich_message === undefined && typeof body.text === "string" && body.text.length > 0
    && body.text.length <= 4096 && (rows === undefined || (Array.isArray(rows) && validButtons(rows)));
}

export function startProbeMock(port = 0) {
  return startMock(port);
}

export async function startMock(port = 0, options = {}) {
  const calls = [];
  const messages = new Map();
  const messageKey = (chatId, messageId) => `${chatId}:${messageId}`;
  let nextMessageId = 1;

  function dispatch(method, body, reply, files) {
    const badRequest = description => reply(400, { ok: false, error_code: 400, description });
    const ok = result => reply(200, { ok: true, result });
    const { chat_id: chatId, message_id: messageId, ...content } = body;
    if (["pinChatMessage", "unpinChatMessage", "unpinAllChatMessages"].includes(method)) {
      return reply(403, { ok: false, error_code: 403, description: "pinning is disabled" });
    }
    const custom = options.handle?.(method, body);
    if (custom) return reply(custom.error_code ?? 200, custom);
    const key = messageKey(chatId, messageId);

    if (method === "answerCallbackQuery") {
      if (typeof body.callback_query_id !== "string" || (body.text ?? "").length > 200) {
        return badRequest("invalid callback answer");
      }
      return ok(true);
    }
    if (!Number.isSafeInteger(chatId) || chatId === 0) return badRequest("chat_id required");

    switch (method) {
      case "sendMessage":
      case "sendRichMessage": {
        if (chatId > 0 && !options.privateChats?.has(chatId)) {
          return reply(403, { ok: false, error_code: 403, description: "bot can't initiate conversation" });
        }
        if (!validContent(content, method === "sendRichMessage", files)) return badRequest("invalid message content");
        const message = {
          message_id: nextMessageId++,
          date: 1780272000,
          chat: chatId > 0 ? { id: chatId, type: "private" } : { id: chatId, type: "supergroup", title: "Тест Quizzy" },
          ...(options.bot && { from: options.bot }),
          ...content,
        };
        messages.set(messageKey(chatId, message.message_id), message);
        return ok(message);
      }
      case "editMessageText": {
        const current = messages.get(key);
        if (!current) return badRequest("message to edit not found");
        if (!validContent(content, content.rich_message !== undefined, files)) return badRequest("invalid edit content");
        const { message_id, date, chat, from, ...previousContent } = current;
        if (isDeepStrictEqual(content, previousContent)) {
          return badRequest("message is not modified");
        }
        const message = { message_id, date, chat, ...(from && { from }), ...content };
        messages.set(key, message);
        return ok(message);
      }
      default:
        return reply(404, { ok: false, error_code: 404, description: "unknown mock method" });
    }
  }

  const server = createServer(async (request, response) => {
    const reply = (status, body) => {
      response.writeHead(status, { "Content-Type": "application/json" });
      response.end(JSON.stringify(body));
    };
    const match = request.url.match(/^\/botprobe\/([a-zA-Z]+)$/);
    if (request.method !== "POST" || !match) {
      reply(404, { ok: false, error_code: 404 });
      return;
    }

    let body;
    const files = new Set();
    try {
      const type = request.headers["content-type"] ?? "";
      const multipart = type.startsWith("multipart/form-data;");
      const chunks = [];
      let size = 0;
      for await (const chunk of request) {
        size += chunk.length;
        if (size > (multipart ? 4_000_000 : 256_000)) {
          reply(413, { ok: false, error_code: 413 });
          return;
        }
        chunks.push(chunk);
      }
      const data = Buffer.concat(chunks);
      if (multipart || type === "application/x-www-form-urlencoded") {
        // The Go client posts forms, including JSON-encoded keyboard objects.
        const fields = await new Response(data, { headers: { "content-type": type } }).formData();
        body = {};
        for (const [key, value] of fields) {
          if (typeof value === "string") body[key] = value;
          else if (value.size > 0) files.add("attach://" + key);
        }
        for (const key of ["chat_id", "user_id", "message_id", "rich_message", "reply_markup"]) {
          if (key in body) body[key] = JSON.parse(body[key]);
        }
      } else {
        body = JSON.parse(data.toString());
      }
      if (!body || typeof body !== "object" || Array.isArray(body)) throw new Error("expected JSON object");
    } catch {
      reply(400, { ok: false, error_code: 400, description: "expected JSON object" });
      return;
    }

    const method = match[1];
    calls.push({ method, body });
    dispatch(method, body, reply, files);
  });

  server.listen(port, "127.0.0.1");
  await once(server, "listening");
  return {
    server,
    baseUrl: `http://127.0.0.1:${server.address().port}/botprobe`,
    calls,
    messages,
  };
}
