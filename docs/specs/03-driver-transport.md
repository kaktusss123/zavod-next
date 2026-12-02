# Мини-спека 03: JsonRpcStdioTransport и первый драйвер Gate 1

**Волна:** Wave 1 (параллельно с 01, 02, 05)  
**Зона владения:** `internal/driver/`  
**Контракт:** реализует `domain.HarnessDriver` и `domain.DriverSession` из `internal/domain`

## Цель

Построить один надёжный переиспользуемый stdio-транспорт процессов (без дублирования между `codex`/`agy`/`pi`) и реализовать **первый реальный драйвер для Gate 1 пилота** (`codex` или `pi`, затем по тому же шаблону подключаются остальные на Gate 2).

## Требования

1. **Общий `ProcessTransport` / `JsonRpcStdioTransport` (`internal/driver/transport/`):**
   - Запуск CLI с очисткой секретов окружения (`scrubEnv`), отдельной process group (`Setpgid: true`), на Linux `Pdeathsig: syscall.SIGKILL`.
   - Построчное чтение NDJSON с жёстким лимитом фрейма **4 MiB** (переполнение переводит транспорт в `failed`, не вызывает OOM).
   - Идемпотентный `Close(ctx)` с `sync.Once`: `SIGTERM` по `-pgid` → grace (500ms) → `SIGKILL` по `-pgid` (с безопасным fallback при `EPERM`/`ESRCH` — закрывает баг двойного `SIGTERM` из v1).
   - Конкурентная безопасность записи в `stdin` и таблицы `pending` RPC-запросов (с таймаутами и немедленным отказом всех `pending` при выходе процесса).
2. **Драйвер Gate 1 (`internal/driver/codex/` и/или `internal/driver/pi/`):**
   - Полный маппинг событий CLI в канонические `domain.NewStreamEvent` (thinking, text delta, tool_started/updated/finished с raw args/output для X-Ray, dialog_opened/resolved, turn_finished, нативные субагенты).
   - Точная классификация `DeliveryOutcome` (`Delivered | NotSent | Uncertain`) самим драйвером.
   - Корректная обработка окна `StopTurn` у Codex до получения `turnId` (отправка `turn/interrupt` сразу при появлении `turnId` или эскалация по таймауту).
   - Реализация `Capabilities()` с честными флагами (`DialogAnswerMode`, `SupportsSteer`, `SandboxHotExpand`, `SandboxHotRevoke`).
   - Справочник реальных квирков CLI можно сверять по `/srv/workspace/repos/zavod/src/codex-runtime.mjs` и `src/pi.mjs` (read-only), но код писать чисто с нуля по Go-идиомам.

## Обязательные тесты (`go test -race ./internal/driver/...`)

- На fake-CLI helper-процессе (Go test binary pattern `TestHelperProcess`):
  - нормальный ход: thinking + tool calls + text + turn_finished;
  - фрейм > 4 MiB корректно завершает транспорт с ошибкой;
  - `Close()` вызывается 3 раза параллельно → ровно один цикл `SIGTERM → SIGKILL`, дочерняя process group мертва, нет утечек горутин;
  - классификация `NotSent` (закрытый stdin до записи) vs `Uncertain` (процесс упал после записи до ack);
  - `StopTurn` в окне до получения `turnId` и во время активного хода.
