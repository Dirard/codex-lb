# Go v1.24.0 — OpenAI GPT-Live 1.2

## Изменения

Добавлена поддержка OpenAI API GPT-Live 1.2 через внешний OpenAI-compatible Model source.

В админке у источника появился переключатель **Live** и кнопка добавления модели `gpt-live-1.2`. Для Live требуется HTTPS-адрес, зашифрованный API key и включённая модель `gpt-live-1.2`.

Клиенты создают WebRTC-сессию через `POST /v1/live/sessions`. codex-lb передаёт SDP в OpenAI, возвращает SDP answer и подключает серверный sideband для учёта сессии. `session.closed` с финальным `usage.seconds` закрывает reservation. Отсутствующий или некорректный финальный usage остаётся на reconciliation.

Существующий ChatGPT subscription маршрут `/v1/live/calls` не изменён. OpenAI project API key не передаётся клиенту или в ChatGPT subscription adapter.

## Обновление

Обновление не требует миграции SQLite. Существующие Model sources остаются с Live disabled. После установки откройте настройки Model sources, включите Live, добавьте `gpt-live-1.2` и сохраните OpenAI project API key.

## Проверки и ограничения

- `make web-check`, `make web-deps build` и `make test-web-contract` пройдены.
- `make check` проходит по коду Live и всем основным пакетам. В одном полном прогоне нестабильно падает существующий `TestVideoTokensRefreshOnceAndRotate`, который не связан с этой функцией.
- Добавлены loopback HTTP/WebSocket и application regression tests для source routing, session.id, sideband retry, owner binding, reconciliation и отсутствующего usage.
- Запросы к реальному OpenAI API не выполнялись. Публикация релиза не обновляет работающий сервер.
