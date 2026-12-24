const webApp = window.Telegram?.WebApp;
const expectedStart = "probe-team-a";
const element = id => document.getElementById(id);

function startStatus(value) {
  if (!value) return "Ключ отсутствует";
  return value === expectedStart ? "Получен ожидаемый ключ" : "Получен другой ключ";
}

element("client").textContent = webApp
  ? `${webApp.platform} · Web App API ${webApp.version}`
  : "Telegram SDK недоступен";
element("launch").textContent = webApp?.initData ? "Данные запуска получены" : "Нет данных запуска";
element("start").textContent = startStatus(webApp?.initDataUnsafe?.start_param);
element("query-start").textContent = startStatus(new URLSearchParams(location.search).get("tgWebAppStartParam"));
webApp?.ready();

async function checkCookie(set = false) {
  const button = element("check-cookie");
  button.disabled = true;
  try {
    if (set) {
      const issued = await fetch("/cookie", { method: "POST" });
      if (!issued.ok) throw new Error();
    }
    const checked = await fetch("/cookie");
    if (!checked.ok) throw new Error();
    const { received } = await checked.json();
    element("cookie").textContent = received ? "Сервер получил cookie" : "Сервер не получил cookie";
  } catch {
    element("cookie").textContent = "Ошибка запроса cookie";
  } finally {
    button.disabled = false;
  }
}

element("check-cookie").onclick = () => checkCookie(true);
checkCookie();
