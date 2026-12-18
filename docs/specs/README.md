# Мини-спеки для запуска в Swarm (`zavod-next`)

Для текущих изменений начните с [карты проекта](../../AGENTS.md). Ниже приведены задания и порядок работы при первоначальной параллельной разработке.

Каждая мини-спека предназначена для **одного агента Swarm** со строго выделенной зоной владения файлами. Перед началом работы агент читает:
1. [docs/SPEC.md](../SPEC.md) (принципы и инварианты);
2. [docs/ARCHITECTURE.md](../ARCHITECTURE.md) (матрица операций, Go-порты, WS-контракт);
3. свою мини-спеку из таблицы ниже.

Для интерфейса см. [сценарии, макеты и правила поведения](../DESIGN.md).

## Порядок волн и владение общими файлами

| Волна | Мини-спека | Зона владения файлами | Зависит от |
|---|---|---|---|
| **Wave 0** *(Gate 0, 1 агент)* | [00-gate0-codegen.md](00-gate0-codegen.md) | `go.mod`, `go.sum` *(базовые зависимости всех волн)*, `Makefile`, `.golangci.yml`, `api/openapi.yaml`, `internal/domain/`, `internal/gen/api/`, `web/package.json` *(init + codegen скрипты)*, `web/src/gen/` | — *(Go 1.27.4 доступен)* |
| **Wave 1** *(3 + 1 параллельно)* | [01-sqlite-store.md](01-sqlite-store.md) | `migrations/`, `sqlc.yaml`, `sqlc/`, `internal/gen/db/`, `internal/store/` | Wave 0 |
| **Wave 1** *(3 + 1 параллельно)* | [02-session-engine.md](02-session-engine.md) | `internal/engine/` | Wave 0 |
| **Wave 1** *(3 + 1 параллельно)* | [03-driver-transport.md](03-driver-transport.md) | `internal/driver/` | Wave 0 |
| **Wave 1** *(3 + 1 параллельно)* | [05-web-pilot-ui.md](05-web-pilot-ui.md) | `web/` *(принимает владение `web/package.json` от 00; не правит `web/src/gen/` и `web/embed.go`)* | Wave 0 |
| **Wave 2** *(2 агента параллельно)* | [04-http-ws-peer.md](04-http-ws-peer.md) | `internal/transport/` | Wave 0 + интерфейсы Wave 1 |
| **Wave 2** *(2 агента параллельно)* | [06-workspace-diff.md](06-workspace-diff.md) | `internal/workspace/` | Wave 0 |
| **Wave 3** *(выделенный агент-интегратор)* | Сборка и Gate 1 пилот | `cmd/zavod/`, `web/embed.go`, финальный `go.mod`/`go.sum` tidy, интеграционные тесты (настоящий SQLite + `engine` + 2-нодовый Hub/Node) | Wave 1 + Wave 2 |

## Правила владения общими файлами и стыковки

- **`go.mod` / `go.sum`:** Wave 0 сразу прописывает согласованные зависимости (`chi`, `modernc.org/sqlite`, `goose`, `coder/websocket`, выбранный OpenAPI runtime). Агенты Wave 1–2 **не** правят `go.mod`/`go.sum` (при острой необходимости дополнительной зависимости запрашивают добавление у координатора); финальный `go mod tidy` делает интегратор Wave 3.
- **`web/package.json`:** инициализируется в Wave 0 со скриптом `gen:api`, затем целиком переходит во владение агента `05-web-pilot-ui`.
- **`web/embed.go` и сборка бинарника с `web/dist`:** принадлежат выделенному интегратору Wave 3 (координатор только ревьювит и принимает работу, не пишет код интеграции сам).
- **Проверка стыков:** после Wave 1–2 интегратор Wave 3 обязан прогнать сквозные тесты на **настоящем SQLite + `engine`** (F1.3) и **2-нодовом Hub/Node с одним открытым браузерным WS** (F2) под `go test -race ./...`.
