# Запуск и проверки Quizzy

## Локальный PostgreSQL

Установите Docker с Compose v2. Команды выполняются из корня репозитория. Для запуска БД достаточно Docker и локального `.env`. PostgreSQL сам создаёт базу и пользователя при первом запуске с пустым томом.

### Настройки окружения

Скопируйте `.env.example` в `.env` командой `cp .env.example .env` или `Copy-Item .env.example .env` в PowerShell. Задайте локальный пароль в `POSTGRES_PASSWORD` и замените `CHANGE_ME` в `DATABASE_URL` на тот же пароль с URL-кодированием. В `.env` используйте одинарные кавычки вокруг `POSTGRES_PASSWORD`, если пароль содержит `$` или пробелы. Храните реальные значения в локальном `.env` или в настройках окружения деплоя. В Git хранится только шаблон `.env.example`.

| Переменная | Назначение |
| --- | --- |
| `APP_ENV` | `local` для разработки, `test` для изолированных тестов, `production` для рабочего окружения. |
| `HTTP_ADDR` | Адрес HTTP-сервера Go. По умолчанию `:8080`. |
| `DATABASE_URL` | Строка подключения Go. В ней укажите те же имя базы, пользователя и пароль, что заданы для PostgreSQL. |
| `POSTGRES_DB`, `POSTGRES_USER`, `POSTGRES_PASSWORD` | Compose передаёт эти значения для инициализации пустого тома. Изменение переменных после инициализации не меняет существующую базу или учётные данные. |
| `POSTGRES_PORT` | Порт на хосте. По умолчанию Compose публикует `127.0.0.1:5432`. Если порт занят, задайте, например, `55432` и замените порт в строке подключения с хоста. |
| `IMPORT_INTERVAL` | Интервал импорта в формате длительности Go. Значение по умолчанию `3h`. |
| `EXTERNAL_DELIVERY_ENABLED` | По умолчанию `false`. Для локального запуска оставьте `false`, поля для токена и секрета Telegram можно оставить пустыми. |

- Для Go на хосте экспортируйте переменные приложения из локального `.env` в окружение процесса. Используйте `postgres://quizbot:CHANGE_ME@localhost:5432/quizbot?sslmode=disable` с вашим локальным паролем и портом.
- Для приложения в той же сети Compose используйте `postgres://quizbot:CHANGE_ME@db:5432/quizbot?sslmode=disable`. `POSTGRES_PORT` меняет только порт на хосте.

`sslmode=disable` в примерах предназначен для локальной разработки. В `production` задайте отдельные секреты и параметры TLS для своего окружения, оставьте PostgreSQL во внутренней сети. Полный список переменных приведён в [§13.1 плана MVP](QuizBot_MVP.md#ops).

### Запуск и проверка соединения

```sh
docker compose --env-file .env -f infra/compose.yaml up -d --wait db
docker compose --env-file .env -f infra/compose.yaml exec db psql -h db -U quizbot -d quizbot -W -c 'SELECT 1'
```

`up --wait` ждёт готовности PostgreSQL. Введите локальный пароль по запросу `psql`. Ожидаемый результат запроса — `1`. Если вы изменили `POSTGRES_USER` или `POSTGRES_DB`, подставьте свои значения вместо `quizbot`. Если `psql` установлен на хосте, можно проверить соединение с хоста через `psql -h localhost -p 5432 -U quizbot -d quizbot -W -c 'SELECT 1'`, указав свой `POSTGRES_PORT`.

### Проверка сохранения данных при перезапуске

Откройте `psql` в локальной БД и введите пароль по запросу.

```sh
docker compose --env-file .env -f infra/compose.yaml exec db psql -h db -U quizbot -d quizbot -W
```

```sql
CREATE TABLE IF NOT EXISTS quizzy_persistence_check (id integer PRIMARY KEY);
INSERT INTO quizzy_persistence_check (id) VALUES (1) ON CONFLICT DO NOTHING;
\q
```

Пересоздайте контейнер и прочитайте запись.

```sh
docker compose --env-file .env -f infra/compose.yaml down
docker compose --env-file .env -f infra/compose.yaml up -d --wait db
docker compose --env-file .env -f infra/compose.yaml exec db psql -h db -U quizbot -d quizbot -W -c 'SELECT id FROM quizzy_persistence_check WHERE id = 1'
```

Ожидаемый результат — одна строка с `id = 1`. Compose хранит данные в именованном томе `postgres_data`. Используйте `down` без флага `--volumes`, чтобы сохранить данные. Для нескольких локальных копий задайте отдельные `COMPOSE_PROJECT_NAME` и `POSTGRES_PORT` в `.env` каждой копии.

## Входящие события Telegram

При `EXTERNAL_DELIVERY_ENABLED=false` команда `serve` не регистрирует webhook, не запускает polling и не обрабатывает очередь Telegram. Для локальной проверки без доступа к Telegram выполните из `backend/` команды ниже. Нужен Docker. Тесты поднимают PostgreSQL и заменяют HTTP-транспорт Bot API.

```sh
go test -count=1 -v -run 'TestSetup' ./internal/teams
go test -count=1 -v ./internal/telegram
```

Для стенда используйте отдельного бота и одну БД на бота. Задайте `TELEGRAM_BOT_TOKEN`, `TELEGRAM_BOT_USERNAME`, `PUBLIC_BASE_URL` с HTTPS и `EXTERNAL_DELIVERY_ENABLED=true`. После `quizbot migrate` запустите `quizbot serve`. Выберите один режим.

- При `TELEGRAM_UPDATE_MODE=webhook` задайте `TELEGRAM_WEBHOOK_SECRET`. При старте сервис вызывает `setWebhook` для `/telegram/webhook`. На прокси завершайте TLS, перезаписывайте `X-Forwarded-Proto` значением `https` и передавайте `X-Telegram-Bot-Api-Secret-Token`. Закройте прямой доступ к порту приложения.
- При `TELEGRAM_UPDATE_MODE=polling` запускайте один экземпляр. Для бота с действующим webhook запуск прервётся. Сервис не удаляет webhook и не сбрасывает накопленные обновления.

В группе назначьте бота администратором с правами отправлять и закреплять сообщения. Администратор Telegram выполняет `/setup` от своего имени. Первое подключение ставит в очередь `REFRESH_PIN`. Для проверки повторов смотрите `status`, `attempts`, `lease_until` и `processed_at` в `telegram_inbox`. После сбоя обработчик подберёт событие по истечении минутной аренды. Утрата прав бота приостанавливает доставку в конкретную группу до восстановления прав.

## Проверки pull request

Для PR в `main` [PR checks](../.github/workflows/ci.yml) запускает три задания независимо друг от друга на Linux. Публикация `prototype/` выполняется отдельным [процессом Pages](../.github/workflows/pages.yml).

### Go и PostgreSQL

Установите Go из `backend/go.mod`, Docker и C-компилятор. Из `backend/` выполните команды ниже. `gofmt -l .` должен завершиться без вывода. `TestApplication` запускает собственный PostgreSQL через Testcontainers, применяет миграции и проверяет `/healthz` на доступной и отключённой БД.

```sh
export APP_ENV=test CGO_ENABLED=1 EXTERNAL_DELIVERY_ENABLED=false
gofmt -l .
go mod download
go mod verify
go vet ./...
go test -race -count=1 -v ./...
go build ./cmd/quizbot
```

CI также проверяет запуск по [§13.2 плана MVP](QuizBot_MVP.md#ops). Он поднимает БД через Compose, выполняет `quizbot migrate`, запускает `quizbot serve` и ждёт HTTP 200 с телом `ok` от `/healthz`. Для локального повтора поднимите БД по инструкции выше и экспортируйте `DATABASE_URL` и `HTTP_ADDR` из локальной конфигурации.

### OpenAPI и примеры JSON

Из `contracts/` выполните команды из [инструкции контракта](../contracts/README.md#проверка-из-корня-репозитория). `npm test` проверяет схему и примеры, генерирует `api.d.ts`, сверяет результат повторной генерации и компилирует примеры использования типов. Go-тесты проверяют формат JSON после сериализации.

### Mini App и Playwright

Из корня репозитория выполните команды ниже с версиями Node и npm из `web/package.json`. Playwright собирает приложение, открывает локальный предпросмотр и проверяет навигацию, состояния списка и работу с заглушкой Telegram SDK. Сервер Quizzy для этих тестов не требуется.

```sh
npm --prefix contracts ci --ignore-scripts
npm --prefix contracts run generate
cd web
npm ci
npm run typecheck
npm run test
npx playwright install --with-deps chromium
npm run e2e -- --reporter=line,html
```

Для браузерных тестов используйте демонстрационные игры и заглушки внешних систем. CI запускает Go с `EXTERNAL_DELIVERY_ENABLED=false` и использует только тестовые данные. Оставляйте токены Telegram, реальные данные запуска Mini App и учётные данные внешних систем за пределами тестов и отчётов.

При падении браузерного теста откройте запуск Actions и скачайте артефакт `playwright-report`. Отчёт с трассировками хранится 7 дней. Распакуйте его и откройте `index.html`. Ошибки подготовки окружения, сборки и остальных проверок видны в журнале соответствующего задания.
