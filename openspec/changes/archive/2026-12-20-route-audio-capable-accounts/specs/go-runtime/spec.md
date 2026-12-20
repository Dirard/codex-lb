## ADDED Requirements

### Requirement: Audio continuations retain provider-compatible transport

Автоматический выбор транспорта для ChatGPT subscription MUST учитывать
структурированные аудиоблоки в `input`, включая блоки внутри результатов
инструментов. При наличии аудиоблока и отсутствии явной настройки
`upstream_stream_transport=http` прокси MUST использовать upstream WebSocket,
включая продолжение треда после локального восстановления истории. Явная
настройка `upstream_stream_transport=http` MUST сохранять HTTP-транспорт.

#### Scenario: Audio continuation keeps WebSocket

- GIVEN модель ChatGPT subscription поддерживает audio и transport policy равна
  `smart`
- AND request input содержит `input_audio` внутри tool output
- AND continuation history была восстановлена локально
- WHEN proxy выбирает upstream transport
- THEN upstream transport равен WebSocket
- AND поле `model` передаётся без подмены

#### Scenario: Explicit HTTP remains authoritative

- GIVEN transport policy явно настроена как `upstream_stream_transport=http`
- AND request input содержит `input_audio`
- WHEN proxy выбирает upstream transport
- THEN upstream transport равен HTTP
