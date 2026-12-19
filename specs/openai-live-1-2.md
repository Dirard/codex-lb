# OpenAI GPT-Live 1.2
- Last edited with skill pack: 0.2.2

## Title and scope

Добавить поддержку OpenAI API GPT-Live 1.2 через внешний Model source с WebRTC и серверным sideband.

## Planning anchor

Пользователь подтвердил, что codex-lb должен полноценно работать с новой моделью OpenAI. Реализация сохраняет существующий subscription Live и добавляет отдельный OpenAI API путь.

## Connected groups or observed existing logic

- Текущий /v1/live/calls использует subscription-specific quicksilver transport и остаётся без изменений.
- ModelSource уже хранит внешний URL, список моделей и зашифрованный API key.
- WebRTC SDP создаётся HTTP endpoint, а media идёт напрямую между клиентом и OpenAI. Для серверного учёта OpenAI предоставляет sideband WebSocket /v1/live/sessions/{id}/attach.

## Use cases

### 1. Создать OpenAI Live-сессию
API key --выбрать Live source--> OpenAI /v1/live/sessions --вернуть SDP--> клиент

Implementation Logic:
- Добавить supportsLive в provider config, включить его в админскую форму и выбрать источник по model source routing.
- Проверить API key, модель, SDP, HTTPS и лимиты до upstream.
- Зарегистрировать resource owner и reservation после успешного создания.

Tests:
- description: Loopback OpenAI HTTP stub проверяет bearer, тело, 201, SDP, отсутствие ключа в ответе и отказы.

### 2. Завершить сессию и учесть расход
OpenAI sideband --session.closed--> usage duration --settlement--> report

Implementation Logic:
- Подключать sideband на отдельной goroutine, отменять и join на всех ветках.
- Считывать только ограниченные lifecycle events. session.closed settle once, disconnect keep reconciliation.

Tests:
- description: Loopback WebSocket проверяет usage.updated, session.closed, duplicate terminal event, disconnect and reconciliation.

### 3. Сохранить subscription Live
subscription key --/v1/live/calls--> quicksilver

Implementation Logic:
- Не менять existing ChatGPT provider route. New OpenAI provider path is selected only by explicit Live-capable external source.

Tests:
- description: Existing subscription tests remain green and verify no OpenAI endpoint is called.

## Implementation checklist

- [x] 1.1 Add OpenSpec artifacts and source Live capability with round-trip tests.
- [x] 1.2 Add application route, source selection, reservation and resource ownership.
- [x] 1.3 Add OpenAI HTTP/WebSocket provider adapter with bounded events.
- [x] 1.4 Add admin form/catalog support for Live source and gpt-live-1.2.
- [x] 1.5 Run focused gates and archive OpenSpec. Full release gates and binaries remain a release step.

## Open questions

None. The OpenAI API contract and current codex-lb subscription behavior are distinct.

## Decision log

- 2026-12-18. OpenAI Live uses project API keys and /v1/live/sessions. It cannot reuse ChatGPT subscription tokens or the quicksilver alpha route.
- 2026-12-18. Live usage is authoritative only after session.closed. Missing terminal events stay reserved for reconciliation.
