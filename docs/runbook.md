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

Для стенда используйте отдельного бота и одну БД на бота. Задайте `TELEGRAM_BOT_TOKEN`, `TELEGRAM_BOT_USERNAME`, `PUBLIC_BASE_URL` с HTTPS и список разрешённых групп `TEST_CHAT_IDS`. После проверки адресатов установите `EXTERNAL_DELIVERY_ENABLED=true`. После `quizbot migrate` запустите `quizbot serve`. Выберите один режим.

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

Для браузерных тестов используйте демонстрационные игры и заглушки внешних систем. В проверке запуска Go доставка выключена. В конце задания Mini App сценарий [HTTPS-стенда](#https-стенд) включает доставку внутри изолированной сети к заглушке. Оставляйте токены Telegram, реальные данные запуска Mini App и учётные данные внешних систем за пределами тестов и отчётов.

При падении браузерного теста откройте запуск Actions и скачайте артефакт `playwright-report`. Отчёт с трассировками хранится 7 дней. Распакуйте его и откройте `index.html`. Ошибки подготовки окружения, сборки и остальных проверок видны в журнале соответствующего задания.

## HTTPS-стенд

Команды выполняются из корня чистого checkout в Bash с Git, Docker с Linux-контейнерами и Compose v2 с поддержкой `!reset` (проверено на 2.31). Для локальной проверки нужны также OpenSSL 3, Node 24.13.0 и Chromium Playwright. В Windows используйте Git Bash. Не экспортируйте настройки другого окружения в эту оболочку. Переменные процесса имеют приоритет над `--env-file`.

### Локальная проверка без Telegram

```bash
bash infra/build.sh
(cd web && npm ci && npx playwright install chromium)
bash infra/smoke.sh 46442
```

Выберите свободный порт на 127.0.0.1. Сборка берёт из `git archive HEAD` только backend, web и конфигурацию Nginx. Версию Go читает из того же коммита. Тег локального образа и метка `org.opencontainers.image.revision` содержат полный SHA. Для первой сборки нужен доступ к базовым образам и зависимостям. Публикации нет. GitHub Pages по-прежнему собирает только `prototype/`. Для обычной разработки остаётся [базовый Compose с loopback-портом БД](QuizBot_MVP.md#ops).

Сценарий создаёт отдельный проект, одноразовые ключи и пустой том. В отдельной БД он намеренно создаёт конфликт с первой миграцией. Ожидается ошибка запуска контейнера, ноль применённых миграций и остановленный прокси. Затем на чистой БД сценарий проверяет все миграции, внутренний `GET /healthz` с ответом `ok`, отсутствие опубликованных портов у БД, приложения и заглушки, HTTPS и журналы. Chromium с мобильным экраном открывает Mini App, получает отказ на изменённый вход, входит по подписанным синтетическим данным и выходит. Старая cookie перестаёт действовать. В конце скрипт удаляет только свой Compose-проект с томом. Локальные ключи в игнорируемом `infra/.local-quizzy-smoke-*` действуют три дня.

Для ручного повтора задайте уникальные имя и порт. Запускайте в чистой оболочке с синтетическими настройками.

```bash
project=quizzy-local-44
port=46441
bash infra/local.sh "$project" "$port"
dir="infra/.local-$project"
export REVISION=$(git rev-parse HEAD)
stack() {
  docker compose -p "$project" --env-file "$dir/.env" -f infra/compose.yaml \
    -f infra/compose.https.yaml -f infra/compose.stub.yaml "$@"
}
stack up --wait
stack ps
stack exec -T app wget -qO- http://127.0.0.1:8080/healthz
curl --cacert "$dir/web.crt" "https://127.0.0.1:$port/"
node web/https-smoke.mjs "$port" "$dir/web.crt"
stack down
```

В этой конфигурации доставка включена только внутри изолированной сети. Имя Bot API ведёт к локальной HTTPS-заглушке с отдельным ключом. Она отвечает только на `getMe` и `setWebhook` синтетического бота. Браузер подставляет объект Telegram WebApp, обращения к API идут через настоящий Nginx и Go. Не устанавливайте тестовые сертификаты в системное хранилище. Не используйте эти ключи, настройки и `compose.stub.yaml` на сервере.

## Действия владельца

### #57 · DNS и сертификаты

Выделите разные имена для стенда и пилота. Укажите A и при наличии IPv6 AAAA на соответствующий сервер, не меняя действующие сайты. Проверьте DNS извне и входящий TCP 443. Для каждого имени получите отдельный сертификат с полной цепочкой через ACME DNS-01. Настройте продление, проверку срока и пересоздание прокси после замены файлов. Доступ к DNS остаётся у владельца.

Оба окружения можно разместить на одном сервере. Используйте разные IP для привязки порта 443 либо внешний прокси с маршрутизацией по имени на разные loopback-порты HTTPS с проверкой сертификатов и сохранением Host. Не открывайте наружу PostgreSQL, служебные порты или HTTP до приложения.

### #59 · тестовый стенд

1. Выберите SHA, выполните `bash infra/build.sh`, сохраните образ предыдущей версии. Для переноса без registry используйте `docker image save` и `docker image load` по защищённому каналу. Сверьте SHA и ID образа на обеих сторонах.
2. Создайте отдельный проект, пустую БД и защищённый каталог вне Git. Файл окружения и закрытые ключи доступны только владельцу (0600), каталог 0700. В `TLS_DIR` положите `web.crt` с цепочкой и `web.key`. Создайте отдельную пару `db.crt` и `db.key` для внутреннего имени `db`, например командой ниже в этом каталоге. Сертификат БД должен читаться приложением и PostgreSQL. Отслеживайте его срок, при замене пересоздайте БД и приложение с тем же томом.

   ```bash
   openssl req -x509 -newkey rsa:3072 -nodes -days 365 -subj /CN=db \
     -addext subjectAltName=DNS:db -keyout db.key -out db.crt
   chmod 600 db.key
   chmod 644 db.crt
   ```
3. Заполните отдельный файл окружения по таблице. Не отправляйте его, вывод `docker compose config`, полные журналы или данные входа в GitHub. Доступ к Docker даёт доступ к окружению контейнеров.

| Параметр | Значение |
|---|---|
| `APP_ENV`, `TLS_DIR` | `test`, абсолютный путь к ключам этого контура |
| `HTTPS_BIND`, `HTTPS_PORT`, `PUBLIC_BASE_URL` | IP привязки, порт и внешний HTTPS-адрес без пути, query и fragment |
| `POSTGRES_PASSWORD` | Собственный случайный пароль. Роль и БД по умолчанию `quizbot` |
| `DATABASE_URL` | `postgres://quizbot:<пароль-в-URL-кодировке>@db:5432/quizbot?sslmode=verify-full&sslrootcert=/tls/db.crt` |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_BOT_USERNAME`, `MINI_APP_SHORT_NAME` | Данные отдельного тестового бота и короткое имя Mini App из BotFather |
| `TELEGRAM_WEBHOOK_SECRET` | Отдельный случайный секрет, например из `openssl rand -hex 32`. Допустимы 1–256 латинских букв, цифр, `_` и `-` |
| `TEST_CHAT_IDS` | Два разных отрицательных ID групп из #56 через запятую. Проверьте состав и права бота |
| `EXTERNAL_DELIVERY_ENABLED`, `ISOLATE_BACKEND` | Сначала `false` и `true`. Остальные значения по [§13.1](QuizBot_MVP.md#ops) |

4. Запустите сборку в отдельном проекте. Замените путь к файлу и имя проекта для своего окружения.

```bash
export REVISION=$(git rev-parse HEAD)
stack() {
  docker compose -p quizzy-test --env-file /etc/quizzy-test/app.env \
    -f infra/compose.yaml -f infra/compose.https.yaml "$@"
}
stack config --quiet
stack up --wait --wait-timeout 120
stack ps
stack exec -T app wget -qO- http://127.0.0.1:8080/healthz
```

Внутри контейнера `HTTP_ADDR=:8080`. После готовности БД выполняется `quizbot migrate && exec quizbot serve`. При ошибке процесс завершается, Nginx ждёт здоровое приложение. Не запускайте несколько экземпляров. После перезагрузки хоста снова выполните `stack up --wait`.

5. Проверьте снаружи валидную цепочку, имя и срок сертификата. Корень возвращает Mini App, `/api/v1/me` без сессии даёт 401, `/healthz`, `/metrics` и `/debug/pprof/` дают 404. При выключенной доставке обработчик webhook отсутствует. Убедитесь, что у БД нет опубликованных портов.
6. В BotFather привяжите тестовый Mini App к адресу стенда. Остановите временный получатель обновлений и polling этого токена. Проверьте очередь, две группы и отсутствие рабочих секретов. Остановите `stack stop proxy app`, смените в файле `ISOLATE_BACKEND=false` и `EXTERNAL_DELIVERY_ENABLED=true`. Выполните `stack down` **без удаления томов** и `stack up --wait` для смены режима сети. Проверьте вход и `/setup` в разрешённых группах. Остальные группы и личные чаты исключены в тестовом режиме с этим списком.
7. Compose использует только webhook. При старте бот сверяет имя и регистрирует `PUBLIC_BASE_URL/telegram/webhook`. POST без секрета возвращает 403, другие методы 405. Для локального polling используйте отдельный тестовый токен, удалите webhook у этого бота, очистите секрет webhook и задайте `TELEGRAM_UPDATE_MODE=polling`. Активный webhook блокирует запуск polling. Выключение доставки само по себе не удаляет регистрацию в Telegram.

### #64 · пилот

После #63 и #54 используйте принятую ревизию, отдельные проект, том, DNS, сертификаты, рабочие секреты, бота и Mini App. Укажите `APP_ENV=production`, удалите `TEST_CHAT_IDS`. Тестовый вход запрещён. Проверьте резервную копию и совместимость отката до миграций. Повторите запуск и проверки #59 с выключенной доставкой. Проверьте вход владельца без рассылки. Включите защищённые ежедневные внешние копии, проверьте первую копию и оповещения. Перед включением доставки проверьте очередь и права бота. Подключайте группы отдельно с согласием администраторов по #48 и #49. В отчёте оставьте только SHA и обезличенный результат.

## Обновление и откат

Запишите предыдущий SHA и сохраните его образ, конфигурацию и проверенную копию БД. Сверьте миграции и форматы очередей обеих версий. При совместимой схеме выполните в той же оболочке с функцией `stack` и прежним проектом следующие команды для целевой ревизии (новой или предыдущей).

```bash
target='полный-SHA'
docker image inspect "quizzy:$target" --format '{{.Id}}'
stack stop proxy app
export REVISION="$target"
stack up --wait --wait-timeout 120
stack exec -T app wget -qO- http://127.0.0.1:8080/healthz
```

Проверьте HTTPS и вход повторно. При ошибке миграции оставьте прокси и приложение остановленными, проверьте причину и уже применённые версии Goose. Автоматического понижения схемы нет. При несовместимости сначала отработайте восстановление копии в отдельной БД и согласуйте перенос последующих записей. Не удаляйте рабочий том.

Для репетиции с двумя уже собранными совместимыми образами выполните `bash infra/smoke.sh 46442 <предыдущий-SHA>` на новой ревизии. Скрипт проверяет обе версии на одном томе и сохранность записей сессий.
