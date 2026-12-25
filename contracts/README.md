# Контракт Quizzy

[OpenAPI 3.1](openapi.yaml) покрывает [§10.2 MVP](../docs/QuizBot_MVP.md#api). Базовый путь `/api/v1` задан в `servers`. В сгенерированном `paths` ключи начинаются с `/me`, `/teams` и т. д. [Решения по спорным ситуациям](../docs/mvp-review.md#решения-для-параллельной-разработки) описывают границы ответственности.

## Проверка из корня репозитория

Использованы Node 24.13.0, npm 11.6.2 и Go 1.27.5. Команды независимы от `web/`, сервера, БД и внешних интеграций.

```sh
cd contracts
npm ci --ignore-scripts
npm test
go vet json_test.go
go test -race -count=1 -v json_test.go
```

Если Go локально нет, вместо обеих команд Go из `contracts/` в PowerShell с Docker Desktop можно выполнить

```powershell
docker run --rm --network none --mount "type=bind,source=$((Get-Location).Path),target=/contracts,readonly" -w /contracts golang:1.27.5-bookworm sh -ec 'go vet json_test.go && go test -race -count=1 -v json_test.go'
```

- `npm test` проверяет документ через Swagger Parser и каждую привязанную пару «пример — схема» через Ajv 2020 с форматами UUID, URI и даты. Файлы в [examples](examples/) без ссылки `externalValue` приводят к ошибке. Сравнение места и числа команд и проверка ID по снимку выполняются отдельно в [verify.mjs](verify.mjs). Эти правила также обязан проверять сервер.
- `npm run generate` создаёт локальный `api.d.ts`. Тест повторяет генерацию с `--check` и компилирует [пример использования типов](types.test.ts) в строгом режиме. Для приложения импортируйте `import type { paths, operations, components } from "./api"` с путём к сгенерированному файлу.
- [Тесты Go](json_test.go) используют типизированные структуры для записи, итогов и поля `game.result` архивной карточки. Сравнение JSON после сериализации обнаруживает пропавшие поля, неверный регистр, замену `[]` на `null` и потерю нулей. Это проверка формата обмена до реализации HTTP-обработчиков.

## Сценарии для заглушек

Все имена, ID и даты условные. Каждый файл содержит тело одного запроса или ответа. Заголовки и HTTP-статус берите из операции в спецификации.

| Сценарий | Файлы в `examples/` и ожидаемое поведение |
|---|---|
| Две команды | `me.json`, `games.json`, `my-games.json`, `game.json`. У Димы разные права и две записи на одно событие. Только в личном списке есть ссылки на пересечение. |
| Последнее место | `last-seat.json` и `waitlist.json` — ответы двум игрокам по порядку. `left.json` показывает выход третьего после продвижения первого ожидающего. Старый ID с новым ключом даёт 409 из `stale-leave.json`. |
| Управление | `catalog.json`, `tasks.json` показывают частичный импорт, уже выбранную игру и перенос. `manual-draft.json`, `import-draft.json` — разные POST. После `preview.json` клиент отправляет `publish.json`. В `published.json` закреп ещё обновляется. |
| Архив | Сравните `archive.json` с `my-archive.json`. Свою отметку LEFT видит только владелец. В `cancelled-game.json` нет правки итогов. |
| Явка | В `no-result.json` отчёта нет. Изначально форма отмечает весь основной состав, включая гостя. `zero-attendance.json` и `zero-score.json` — отдельные сохранённые варианты. В `place-only.json` и `teams-only.json` известна только одна часть места в рейтинге. |
| Исправление итогов | `save-first.json` отправляет версию 0 и семь пришедших. `save-edit.json` отправляет версию 1, добавляет замену и число команд. В `result.json` и `archived-game.json` сохранена версия 2. При 409 из `conflict.json` перечитать игру. Для 422 и 401 есть `invalid-result.json` и `expired.json`. |
