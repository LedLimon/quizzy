# Quizzy Mini App

Локальный каркас работает на демонстрационных играх. Навигация и состояния списка доступны без бэкенда и токена бота. При запуске из Telegram приложение загружает [Telegram Web Apps SDK](https://core.telegram.org/bots/webapps#initializing-mini-apps) и использует светлую или тёмную схему и безопасные отступы клиента. В обычном браузере оформление следует системной теме.

## Запуск

В каталоге `web/` используйте Node.js `24.13.0` и npm `11.6.2`.

```sh
npm ci
npm run dev
```

К адресу, который выведет Vite, можно добавить `?demo=loading`, `?demo=empty` или `?demo=error`. В режиме ошибки первый запрос завершается сбоем, а кнопка «Повторить» загружает расписание.

## Проверки

```sh
npm run typecheck
npm run test
npm run build
npx playwright install chromium
npm run e2e -- shell.spec.ts
```

Playwright собирает приложение, запускает локальный предпросмотр сборки и подставляет тестовый SDK для проверки темы и отступов Telegram. Проверка в клиентах Telegram предусмотрена в [#58](https://github.com/LedLimon/quizzy/issues/58).
