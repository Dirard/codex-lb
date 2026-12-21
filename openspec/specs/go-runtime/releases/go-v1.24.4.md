# Go v1.24.4

## Обновление

- Включён фактический код исправления audio transport.
- Аудио в текущем input и сохранённой истории выбирает upstream WebSocket при
  автоматической политике, даже если каталог временно не содержит
  `prefer_websockets`.
- Явный HTTP и pinned policy остаются без изменений.

Этот patch-релиз заменяет ошибочно упакованный `go-v1.24.3`, в котором были
только release notes и спецификации без runtime-изменений.

## Проверки и ограничения

- Целевые audio/application/provider тесты проходят.
- Полный gate имеет независимый сбой `TestVideoTokensRefreshOnceAndRotate`,
  связанный с video fixture capacity, вне изменений этого релиза.
- Архивы собираются для Linux amd64 и arm64.
