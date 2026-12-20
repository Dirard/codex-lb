# Audio transport compatibility

## Goal

Сохранить поведение прямого Codex для запросов с аудио после локального
восстановления истории и исключить ошибочную привязку проблемы к аккаунту.

## Slice

- request parsing marks nested audio content
- transport policy uses the mark for automatic ChatGPT WebSocket selection
- explicit HTTP remains available for operators
- tests cover HTTP ingress, WebSocket ingress, nested tool output and provider
  request model preservation

## Checklist

- [x] request model remains `gpt-6.3-astra`
- [x] audio continuation uses WebSocket under `smart`
- [x] explicit HTTP is unchanged
- [x] no account failover is introduced
