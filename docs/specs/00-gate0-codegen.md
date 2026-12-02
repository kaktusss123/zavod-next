# Мини-спека 00: Gate 0 — OpenAPI Codegen и заморозка контрактов

**Волна:** Wave 0 (блокирует Wave 1; стартует первой)  
**Зона владения:** `go.mod`, `go.sum`, `Makefile`, `.golangci.yml`, `api/openapi.yaml`, `internal/domain/`, `internal/gen/api/`, `web/package.json` *(init)*, `web/src/gen/`

## Цель

1. Проверить и выбрать Go OpenAPI генератор (`oapi-codegen` vs `ogen`) на реальном discriminated union `StreamEvent` (8 вариантов) и REST-командах.
2. Заморозить **полную матрицу операций пилота** из §2 [ARCHITECTURE.md](../ARCHITECTURE.md) в `api/openapi.yaml` (включая явное различие `503 node_offline` до пересылки vs `502 peer_outcome_uncertain` после пересылки в туннель).
3. Заморозить все чистые порты в `internal/domain`: `Store`, `AuthPeerStore`, `EngineService`, `ShellSubscription`, `SessionSubscription`, `HarnessDriver`, `DriverSession`, `DeliveryGuard`, `WorkspaceInspector`.

## Обязательные результаты

- `api/openapi.yaml`: все REST-маршруты из §2 [ARCHITECTURE.md](../ARCHITECTURE.md) + все WS-схемы из §4 (`subscribe.shell`, `subscribe.session`, `shell.snapshot`, `shell.delta`, `node.status`, `session.snapshot`, `session.events`, `session.resync_required`, `session.subscription_error`).
- Сгенерированные Go-типы (`internal/gen/api/`) и TS-типы (`web/src/gen/`) + `make gen` и `make check-gen`.
- `internal/domain/` со всеми портами и доменными ошибками (`ErrConflict`, `ErrNotFound`, `ErrForbidden`, `ErrNodeOffline`, `ErrPeerUncertain`, `ErrLaunchSuperseded`), 0 внешних импортов.
- Pre-pinned `go.mod` с базовыми зависимостями Wave 1–2 (`chi`, `modernc.org/sqlite`, `goose`, `coder/websocket`) и `.golangci.yml` с `depguard` для графа зависимостей.
- Короткий smoke-тест компиляции контракта на трёх потребителях (минимальные stub-проверки сигнатур для `store`, `transport`, `web/src/gen`).

## Вне рамок

- Реализация SQLite, `SessionEngine`, драйверов CLI, HTTP/WS/Peer-сервера и Svelte-компонентов.
