# Архитектура и контракты модулей `zavod-next`

Этот документ фиксирует **границы пакетов, направление зависимостей и межмодульные контракты** для параллельной разработки в Swarm. Любой агент Swarm работает строго внутри своего пакета и обязан соблюдать контракты из этого документа без самовольного изменения чужих интерфейсов.

---

## 1. Структура репозитория и Clean Architecture

```text
zavod-next/
├── api/
│   └── openapi.yaml              # ЕДИНЫЙ контракт REST + WS-схем (Contract 0)
├── migrations/                   # Goose SQL-миграции (SQLite WAL)
├── sqlc/                         # SQL-запросы для sqlc
├── cmd/zavod/                    # Точка входа CLI + сборка зависимостей (Wiring)
├── internal/
│   ├── domain/                   # Слой 1: чистые типы, инварианты, порты (0 внешних I/O)
│   ├── engine/                   # Слой 2: SessionEngine, брокер, 2-фазная доставка, очередь
│   ├── store/                    # Адаптер: SQLite WAL (modernc) + sqlc (1 writer / N readers)
│   ├── driver/                   # Адаптер: JsonRpcStdioTransport + pi / codex / agy
│   ├── workspace/                # Адаптер: папка сессии, agent-kit projection, local git diff
│   ├── transport/                # Адаптер: HTTP (chi), WS /api/ws, Peer Hub/Node Tunnel, Auth
│   └── gen/                      # Сгенерированные Go-типы из api/openapi.yaml и sqlc
└── web/                          # Vite + Svelte 5 + Tailwind v4 + Bits UI + TanStack Virtual
    └── src/
        ├── gen/                  # Сгенерированные TS-типы из api/openapi.yaml
        ├── stores/               # Тонкие WS-сторы на рунах Svelte 5 (shell, session, nodes)
        └── components/           # Sidebar, Inline X-Ray Feed, Right Inspector (Workspace/Diff)
```

### Граф зависимостей (проверяется на ревью и линтером)

```text
              ┌─────────────────────────────────────────┐
              │               cmd/zavod                 │ (composition root)
              └─────┬──────┬───────┬─────────┬──────────┘
                    ▼      ▼       ▼         ▼
             transport  store   driver   workspace
                 │        │       │          │
                 ▼        ▼       ▼          ▼
               engine ───────────────────────┘ (через порты domain)
                 │
                 ▼
               domain   (НОЛЬ импортов из store/driver/transport/workspace/gen)
```

**Жёсткие запреты:**
- `internal/domain` не импортирует ничего, кроме стандартной библиотеки Go.
- `internal/engine` не импортирует `net/http`, `database/sql`, `os/exec`, `chi`, `websocket` и конкретные драйверы (`pi`/`codex`/`agy`).
- `internal/transport` не содержит бизнес-логики переходов состояния — только валидация HTTP/WS, авторизация, маршрутизация `(nodeId)` в локальный `engine` или `PeerRouter`, и сериализация ответов.
- `internal/driver` не знает про SQLite, HTTP, WS и Hub — работает только через колбэки/каналы `DriverEventSink`.
- `web/src/components` не работают с `WebSocket`/`fetch` напрямую — только через типизированные сторы `web/src/stores`.

---

## 2. Ключевые межмодульные контракты (Go-порты в `internal/domain`)

### 2.1. Порт хранилища (`domain.Store` → реализует `internal/store`)

Все критические инварианты (идемпотентность, 2-фазная доставка, `launchAttemptId`, каскадное удаление, транзакционный снимок + `seq`) гарантируются узким транзакционным интерфейсом:

```go
type Store interface {
    NodeMeta(ctx context.Context) (NodeMeta, error)

    // Сессии и запуск
    CreateSession(ctx context.Context, cmd CreateSessionCmd) (CreateSessionResult, error)
    GetSession(ctx context.Context, sessionID string) (Session, error)
    ListShellSnapshot(ctx context.Context) (ShellSnapshot, error) // одна read-tx: items + maxSeq + nodeEpoch
    PatchSession(ctx context.Context, cmd PatchSessionCmd) (Session, error)
    DeleteSession(ctx context.Context, sessionID string) (DeleteResult, error) // 1 tx, ON DELETE CASCADE

    // Инкремент/проверка launchAttemptId и runtime_leases (защита Resume vs Stop/Delete и SIGKILL)
    ReserveLaunch(ctx context.Context, sessionID string) (LaunchReservation, error)
    CommitLaunchStarted(ctx context.Context, res LaunchReservation, lease RuntimeLease) (stillValid bool, err error)
    ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error
    ListStaleLeases(ctx context.Context) ([]RuntimeLease, error)

    // Двухфазная доставка + квитанции
    LookupReceipt(ctx context.Context, commandID, op, targetID, bodyHash string) (*CommandReceipt, error) // ErrConflict если bodyHash другой
    BeginDelivery(ctx context.Context, req BeginDeliveryReq) (DeliveryAttempt, error)
    FinishDelivery(ctx context.Context, attemptID string, state DeliveryState, errCode string) error
    MarkInflightUncertain(ctx context.Context) (int64, error) // восстановление после краша

    // Очередь (intakeCommandId отделён от version/deliveryAttemptId)
    EnqueueMessage(ctx context.Context, cmd EnqueueCmd) (QueuedMessage, *CommandReceipt, error)
    UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (QueuedMessage, error) // bumps version
    DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error
    SetQueuePaused(ctx context.Context, sessionID string, paused bool) error
    NextQueuedForDispatch(ctx context.Context, sessionID string) (*QueuedMessage, error)

    // Диалоги (сначала LookupReceipt, затем условный UPDATE WHERE state='pending')
    OpenDialog(ctx context.Context, d Dialog) (int64, error)
    BeginDialogAnswer(ctx context.Context, req BeginDialogAnswerReq) (DialogAnswerLease, error)
    FinishDialogAnswer(ctx context.Context, requestID, attemptID string, state DialogState, errCode string) error
    CancelDialog(ctx context.Context, requestID string) error

    // Стримы и события (X-Ray дерево: root + subagent)
    UpsertStream(ctx context.Context, s Stream) error
    AppendEvents(ctx context.Context, sessionID string, events []NewStreamEvent) ([]StreamEvent, error)
    ReadSessionSnapshot(ctx context.Context, sessionID string) (SessionSnapshot, error) // 1 read-tx: session+streams+events+queue+dialogs+seq
    ReadEventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]StreamEvent, bool, error)

    // Проекты (единственный источник прав)
    AttachProject(ctx context.Context, sessionID string, p ProjectRef) (ProjectRef, error)
    DetachProject(ctx context.Context, sessionID, projectName string) error
    ListProjects(ctx context.Context, sessionID string) ([]ProjectRef, error)
}
```

### 2.2. Порт харнеса (`domain.HarnessDriver` → реализует `internal/driver`)

```go
type Capabilities struct {
    Harness               string
    SupportsSteer         bool
    SupportsThinking      bool
    SupportsNativeResume  bool
    SupportsSubagents     bool
    DialogAnswerMode      DialogAckMode // "written_to_stdin" | "protocol_acked"
    SandboxHotExpand      bool          // может ли расширять корни без рестарта
    SandboxHotRevoke      bool          // может ли отзывать корни без рестарта
    Models                []ModelInfo
    PermissionModes       []string
}

type DeliveryOutcome struct {
    State   DeliveryState // Delivered | NotSent | Uncertain
    ErrCode string
    Message string
}

type DriverSession interface {
    PID() int
    PGID() int
    NativeSessionID() string
    SendInput(ctx context.Context, input TurnInput) DeliveryOutcome
    Steer(ctx context.Context, input TurnInput) DeliveryOutcome
    RespondDialog(ctx context.Context, requestID string, answer []byte) DeliveryOutcome
    StopTurn(ctx context.Context) error  // обязана не блокироваться на SendInput
    Close(ctx context.Context) error     // SIGTERM -> grace -> SIGKILL по PGID, идемпотентна
}

type HarnessDriver interface {
    Name() string
    Capabilities(ctx context.Context) (Capabilities, error)
    Start(ctx context.Context, spec LaunchSpec, sink DriverEventSink) (DriverSession, error)
}
```

### 2.3. Порт воркспейса и diff (`domain.WorkspaceInspector` → реализует `internal/workspace`)

```go
type WorkspaceInspector interface {
    EnsureSessionDir(sessionID string) (string, error)
    SyncAgentManifest(sessionDir string, projects []ProjectRef) error // строго ONE-WAY запись workspace.json + AGENTS.md
    CanonicalizeProject(rawPath string) (ProjectRef, error)           // realpath + проверки
    InspectWorkspace(ctx context.Context, projects []ProjectRef) (WorkspaceView, error) // ветки, статусы, agent-kit projection
    LocalDiff(ctx context.Context, projects []ProjectRef, opts DiffOpts) (WorkspaceDiff, error)
    ReadAuthorizedFile(ctx context.Context, sessionDir string, projects []ProjectRef, reqPath string) (FileContent, error)
}
```

### 2.4. Порт маршрутизации нод (`domain.NodeRouter` → реализует `internal/transport`)

- Единый интерфейс для HTTP и WS хендлеров:
  - Если `nodeId == localNodeID || nodeId == "local"` → вызов локального `engine.Service` напрямую.
  - Если `nodeId` принадлежит подключённому peer → проксирование RPC/подписки через мультиплексированный WSS-туннель (при `offline` — немедленный `503 node_offline`).

---

## 3. Контракт WebSocket-фреймов (единый `/api/ws`)

Все схемы описываются в `api/openapi.yaml` под `components.schemas` и генерируются в Go и TypeScript:

| Направление | Тип фрейма | Ключевые поля | Правило курсора |
|---|---|---|---|
| Client → Server | `subscribe.shell` | `cursors: map[nodeId]{nodeEpoch, seq}` | Отдельный поток списка; в Gate 1 на реконнект приходит полный `shell.snapshot` по ноде. |
| Client → Server | `subscribe.session` | `subId, nodeId, sessionId, afterEpoch?, afterSeq?` | Независимый курсор `sessionCursor[nodeId][sessionId]`. |
| Client → Server | `unsubscribe.session` | `subId` | Останавливает доставку кадров этой подписки. |
| Server → Client | `shell.snapshot` | `nodeId, nodeEpoch, seq, items[]` | Полностью заменяет срез `nodeId`, сбрасывает `shellCursor[nodeId] = {nodeEpoch, seq}`. |
| Server → Client | `shell.delta` | `nodeId, nodeEpoch, seq, upserts[], removedIds[]` | Применяется только если `epoch == shellCursor[nodeId].epoch && seq > shellCursor[nodeId].seq`. |
| Server → Client | `node.status` | `nodeId, state (online\|offline), nodeEpoch?` | При `offline` UI блокирует запись для этой ноды, сохраняя локальные ноды живыми. |
| Server → Client | `session.snapshot` | `subId, nodeId, sessionId, nodeEpoch, seq, state` | Игнорируется, если `subId` устарел; выставляет `sessionCursor[nodeId][sessionId]`. |
| Server → Client | `session.events` | `subId, nodeId, sessionId, nodeEpoch, events[]` | Игнорируется, если `subId` устарел или `e.seq <= sessionCursor[nodeId][sessionId]`. |
| Server → Client | `session.resync_required` | `subId, nodeId, sessionId, reason` | Клиент переподписывается без `afterSeq` для получения свежего снимка. |

---

## 4. План параллельного выполнения в Swarm

Подробные мини-спеки лежат в [docs/specs/](specs/README.md).

```text
Wave 0 (последовательно, 1 агент — Gate 0):
  [00-gate0-codegen]  api/openapi.yaml + Go/TS codegen + internal/domain порты
         │
         ▼  (мэйн-агент проверяет и замораживает контракты)
Wave 1 (параллельно, 4 Swarm-агента — непересекающиеся каталоги):
  ├── [01-sqlite-store]     migrations/, sqlc/, internal/store/
  ├── [02-session-engine]   internal/engine/ (тесты на моках Store + Driver)
  ├── [03-driver-transport] internal/driver/ (JsonRpcStdioTransport + 1-й драйвер для Gate 1)
  └── [05-web-pilot-ui]     web/ (Vite + Svelte 5 + WS store + 3-pane UI + inline X-Ray)
         │
         ▼
Wave 2 (параллельно, 2 Swarm-агента):
  ├── [04-http-ws-peer]     internal/transport/ (HTTP, WS, Peer Hub/Node Tunnel, Auth)
  └── [06-workspace-diff]   internal/workspace/ (session_projects, one-way manifest, git diff)
         │
         ▼
Wave 3 (мэйн-агент — интеграция и Gate 1 пилот):
  └── cmd/zavod wiring + go test -race ./... + сквозной 2-нодовый пилот + краш-инъекция
```
