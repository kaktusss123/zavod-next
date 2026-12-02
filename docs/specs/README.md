# Мини-спеки для запуска в Swarm (`zavod-next`)

Каждая мини-спека предназначена для **одного агента Swarm** со строго выделенной зоной владения файлами. Перед началом работы агент читает:
1. [docs/SPEC.md](../SPEC.md) (принципы и инварианты);
2. [docs/ARCHITECTURE.md](../ARCHITECTURE.md) (межмодульные контракты и запреты зависимостей);
3. свою мини-спеку из списка ниже.

## Порядок волн

| Волна | Мини-спека | Зона владения файлами | Зависит от |
|---|---|---|---|
| **Wave 0** *(Gate 0, 1 агент)* | [00-gate0-codegen.md](00-gate0-codegen.md) | `go.mod`, `api/openapi.yaml`, `internal/domain/`, `internal/gen/`, `web/src/gen/`, Makefile/scripts | — *(требуется Go 1.24+)* |
| **Wave 1** *(4 агента параллельно)* | [01-sqlite-store.md](01-sqlite-store.md) | `migrations/`, `sqlc/`, `internal/store/` | Wave 0 |
| **Wave 1** *(4 агента параллельно)* | [02-session-engine.md](02-session-engine.md) | `internal/engine/` | Wave 0 |
| **Wave 1** *(4 агента параллельно)* | [03-driver-transport.md](03-driver-transport.md) | `internal/driver/` | Wave 0 |
| **Wave 1** *(4 агента параллельно)* | [05-web-pilot-ui.md](05-web-pilot-ui.md) | `web/` *(кроме `web/src/gen/`)* | Wave 0 |
| **Wave 2** *(2 агента параллельно)* | [04-http-ws-peer.md](04-http-ws-peer.md) | `internal/transport/` | Wave 0 + интерфейсы Wave 1 |
| **Wave 2** *(2 агента параллельно)* | [06-workspace-diff.md](06-workspace-diff.md) | `internal/workspace/` | Wave 0 |
| **Wave 3** *(Main Agent)* | Интеграция и Gate 1 пилот | `cmd/zavod/`, сквозной 2-нодовый тест, ревью всех пакетов | Wave 1 + Wave 2 |

## Правило стыковки для Swarm-агентов

- **Не править чужие каталоги и контракты `internal/domain` / `api/openapi.yaml` молча.** Если обнаружена нехватка поля или метода в контракте — оформить короткий запрос координатору (main agent), который вносит изменение централизованно.
- **Каждая мини-спека сдаётся с зелёными проверками:** `go test -race ./...` + `go vet ./...` (для Go) или `vitest` + `svelte-check` + `eslint` (для `web/`).
