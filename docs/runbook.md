# Локальный PostgreSQL

Установите Docker с Compose v2. Команды выполняются из корня репозитория. Для запуска БД достаточно Docker и локального `.env`. PostgreSQL сам создаёт базу и пользователя при первом запуске с пустым томом.

## Настройки окружения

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

## Запуск и проверка соединения

```sh
docker compose --env-file .env -f infra/compose.yaml up -d --wait db
docker compose --env-file .env -f infra/compose.yaml exec db psql -h db -U quizbot -d quizbot -W -c 'SELECT 1'
```

`up --wait` ждёт готовности PostgreSQL. Введите локальный пароль по запросу `psql`. Ожидаемый результат запроса — `1`. Если вы изменили `POSTGRES_USER` или `POSTGRES_DB`, подставьте свои значения вместо `quizbot`. Если `psql` установлен на хосте, можно проверить соединение с хоста через `psql -h localhost -p 5432 -U quizbot -d quizbot -W -c 'SELECT 1'`, указав свой `POSTGRES_PORT`.

## Проверка сохранения данных при перезапуске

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
