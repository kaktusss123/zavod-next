# ZAVOD (`zavod-next`)

Каждый узел владеет собственной SQLite и процессами CLI-агентов; Hub маршрутизирует запросы и WebSocket-подписки на удалённые узлы без репликации БД.

Слои Clean Architecture (проверяются `depguard` в `golangci-lint`):
- `internal/domain/` — типы, ошибки, порты (0 импортов из адаптеров и `internal/gen/`);
- `internal/engine/` — правила переходов, брокер, двухфазная доставка, очередь, handoff, субагенты (не импортирует адаптеры);
- `internal/store/`, `internal/driver/`, `internal/transport/`, `internal/workspace/`, `internal/updater/`, `internal/zavodmcp/`, `internal/atlassian/`, `internal/forge/` — адаптеры;
- `cmd/zavod/serve.go` — точка сборки зависимостей (`serve`).

## Где искать код

| Область | Точки входа и владельцы |
| --- | --- |
| REST и Peer RPC | `api/openapi.yaml` → `internal/transport/http/`, `internal/transport/convert/`, `internal/transport/peer/` |
| MCP и координация субагентов | `internal/zavodmcp/` (`sessions.go`, `bridge.go`, `atlassian.go`, `server.go`), `internal/transport/node_router.go`, `internal/transport/subagent_coordinator.go` |
| Команды, ходы, handoff, субагенты | `internal/engine/` (`intake.go`, `delivery.go`, `queue.go`, `steer.go`, `dialog.go`, `handoff.go`, `subagents.go`, `broker.go`), `internal/store/` (`store.go`, `session_read.go`, `session_messages.go`, `handoff.go`), `migrations/`, `sqlc/queries/` |
| Авторизация и WebSocket | `internal/transport/auth/`, `internal/transport/ws/` |
| Драйверы, квоты, обновления | `internal/driver/{agy,codex,pi,transport}/`, `internal/engine/{launch,sink,capabilities,quotas}.go`, `internal/updater/`, `internal/process/` |
| Проекты, файлы, Git diff | `internal/engine/workspace.go`, `internal/workspace/` (`project.go`, `files.go`, `files_search.go`, `diff.go`, `uploads.go`, `secret_files.go`) |
| Веб-интерфейс (Svelte 5) | `web/src/` (`main.ts`, `OperatorApp.svelte`, `App.svelte`, `stores/*.svelte.ts`, `lib/`, `components/`), тесты рядом в `__tests__/` |

## Ключевые инварианты

- Событие и мутация состояния фиксируются в одной SQLite-транзакции (`internal/store/`), публикация в брокер идёт строго после коммита.
- Команды записи разделяют приём (`command_intake` / `Idempotency-Key`) и попытку доставки (`delivery_attempts`); неопределённая доставка (`uncertain` / `502 peer_outcome_uncertain`) не повторяется автоматически.
- Курсоры `shell` и `session` независимы; при изменениях WS или peer-протокола проверяйте обратную совместимость со старыми узлами и реконнект.
- Манифесты `workspace.json` и `AGENTS.md` в каталоге сессии односторонние и недоверенные; источник привязок проектов — `session_projects` в SQLite. Закрытые файлы (`0600`) не должны попадать в `/file`, `/diff`, историю и поиск.

## Кодогенерация и проверки

После изменений `api/openapi.yaml`, `migrations/` или `sqlc/queries/` запустите генерацию и проверьте чистоту сгенерированного кода (`web/src/gen/client.ts` и `web/src/gen/smoke.test-d.ts` — ручные):

```sh
make gen-db gen-go gen-web
make check-gen
```

Основные проверки (CI в `.github/workflows/ci.yml` использует Go из `go.mod` и Node.js 24):

```sh
go vet ./...
make lint
go test -race -count=1 ./internal/<package>
go test -race -count=1 ./internal/integration -run '^TestName$'
npm --prefix web run check
npm --prefix web run lint
npm --prefix web test -- <Name>.test.ts
```

## Документация

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — матрица операций, границы портов, контракт WebSocket и внешних интеграций
- [docs/SPEC.md](docs/SPEC.md) — продуктовые решения, инварианты системы и модель данных SQLite
- [docs/DESIGN.md](docs/DESIGN.md) — правила интерфейса и сценарии приёмки
- [docs/DEPLOY.md](docs/DEPLOY.md) — развёртывание, HTTPS, `systemd` и обновление
- [docs/specs/README.md](docs/specs/README.md) — исторические мини-спеки пилота
