import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { pathToFileURL } from "node:url";

const probeCookie = "__Host-quizzy_probe=1";

export async function serveMiniApp(port = 8765) {
  const [page, app] = await Promise.all([
    readFile(new URL("./mini-app/index.html", import.meta.url)),
    readFile(new URL("./mini-app/app.js", import.meta.url)),
  ]);
  const server = createServer((request, response) => {
    const path = request.url.split("?", 1)[0];
    response.setHeader("Cache-Control", "no-store");
    response.setHeader("Referrer-Policy", "no-referrer");
    response.setHeader("X-Content-Type-Options", "nosniff");

    if (request.method === "GET" && path === "/") {
      response.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
      response.end(page);
    } else if (request.method === "GET" && path === "/app.js") {
      response.writeHead(200, { "Content-Type": "text/javascript; charset=utf-8" });
      response.end(app);
    } else if (request.method === "POST" && path === "/cookie") {
      response.writeHead(204, { "Set-Cookie": `${probeCookie}; Path=/; Secure; HttpOnly; SameSite=Lax; Max-Age=900` });
      response.end();
    } else if (request.method === "GET" && path === "/cookie") {
      const received = (request.headers.cookie ?? "").split(";").some(cookie => cookie.trim() === probeCookie);
      response.writeHead(200, { "Content-Type": "application/json" });
      response.end(JSON.stringify({ received }));
    } else {
      response.writeHead(404);
      response.end();
    }
  });
  server.listen(port, "127.0.0.1");
  await once(server, "listening");
  return server;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const server = await serveMiniApp();
  console.log(`Mini App: http://127.0.0.1:${server.address().port}`);
}
