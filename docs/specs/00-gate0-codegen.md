# Мини-спека 00: Gate 0 — OpenAPI Codegen и заморозка контрактов

**Волна:** Wave 0 (блокирует Wave 1; выполняется первой после установки Go 1.24+)  
**Зона владения:** `go.mod`, `Makefile`, `api/openapi.yaml`, `internal/domain/`, `internal/gen/api/`, `web/package.json`, `web/src/gen/`

## Цель

1. Подтвердить эргономику кодогена для discriminated union событий (`oapi-codegen` vs `ogen` на стороне Go + `openapi-typescript` / `openapi-fetch` на стороне TS).
2. Создать и заморозить **единый `api/openapi.yaml`** (REST-команды, разовые чтения и все WS-фреймы `shell`/`session`/`node.status`).
3. Зафиксировать чистый пакет `internal/domain` со всеми доменными типами, ошибками и портами (`Store`, `HarnessDriver`, `DriverSession`, `WorkspaceInspector`, `NodeRouter`), без внешних I/O зависимостей.

## Обязательные результаты

- Короткое сравнение `oapi-codegen` vs `ogen` на реальном `StreamEvent` union (8 вариантов: `user_message`, `thinking_delta`, `text_delta`, `tool_started`, `tool_updated`, `tool_finished`, `dialog_opened`, `turn_finished`) с выбранным победителем и командой регенерации (`make gen`).
- Полный `api/openapi.yaml`, включающий:
  - все REST-пути `/api/nodes/{nodeId}/sessions...`, `Idempotency-Key`, `409 Conflict` / `503 node_offline`;
  - схемы WS-фреймов с `(nodeId, nodeEpoch, seq)` для `shell` и `(subId, nodeId, sessionId, nodeEpoch, seq)` для `session`.
- `internal/domain/` — все типы и интерфейсы из [ARCHITECTURE.md](../ARCHITECTURE.md), `go test ./...` зелёный.
- Проверка актуальности кодогена (`make check-gen`: `git diff --exit-code` после регенерации).
- Базовая конфигурация `.golangci.yml` (запрет необработанных ошибок, `depguard` на запрет импортов из `store/driver/transport` внутрь `domain` и `engine`).

## Вне рамок

- Реализация SQLite, `SessionEngine`, драйверов CLI, HTTP/WS-сервера и Svelte-компонентов.
