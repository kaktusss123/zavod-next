# Мини-спека 03: JsonRpcStdioTransport и первый драйвер Gate 1

**Волна:** Wave 1 (параллельно с 01, 02, 05)  
**Зона владения:** `internal/driver/`  
**Контракт:** реализует `domain.HarnessDriver` и `domain.DriverSession` из `internal/domain`

## Цель

Построить единый переиспользуемый stdio-транспорт с защитой окна `spawn → lease` и синхронным `BeforeWrite` прямо под write-локом stdin, плюс реализовать **первый реальный драйвер для Gate 1 пилота** (`codex` или `pi`).

## Требования

1. **Общий `JsonRpcStdioTransport` (`internal/driver/transport/`):**
   - Запуск CLI с очисткой секретов окружения (`scrubEnv`), отдельной process group (`Setpgid: true`), на Linux `Pdeathsig: syscall.SIGKILL`.
   - **Закрытие окна аварии `spawn → lease` (F1.1):** сразу после `cmd.Start()` (до отправки `initialize` / `session/new` / `thread/resume` в CLI) вызывается `onSpawned(RuntimeLease{PID, PGID, StartedAt})`. Если `onSpawned` вернул ошибку, процесс немедленно убивается (`SIGKILL` по `-pgid`). На платформах без `Pdeathsig` (macOS) до открытия нативной сессии проверяется/удерживается lockfile на `nativeSessionID` (или watchdog-pipe родителя: при закрытии служебного pipe из-за `SIGKILL` родителя wrapper/процесс завершается).
   - **Синхронный `BeforeWrite` (F1.2):** `WriteFrame(frame, guard.BeforeWrite)` захватывает `writeMu`, проверяет живость процесса, вызывает `guard.BeforeWrite()` и **без освобождения мьютекса** пишет байты в `stdin`. Если `BeforeWrite` вернул ошибку — в `stdin` не попадает ни одного байта, возвращается `DeliveryOutcome{State: NotSent}`.
   - Лимит NDJSON-фрейма **4 MiB**; идемпотентный `Close(ctx)` (`sync.Once`: `SIGTERM → 500ms → SIGKILL` по `-pgid`, безопасная обработка `EPERM`/`ESRCH`).
2. **Драйвер Gate 1 (`internal/driver/codex/` и/или `internal/driver/pi/`):**
   - Полный маппинг событий CLI в канонические `domain.NewStreamEvent` (thinking, text delta, tool calls с raw args/output для X-Ray, dialogs, turn_finished, нативные субагенты).
   - Точная классификация `DeliveryOutcome` (`Delivered | NotSent | Uncertain`) самим драйвером.
   - Корректное `StopTurn` у Codex в окне до получения `turnId` (отправка `turn/interrupt` сразу при приходе `turnId` или эскалация по таймауту).
   - Честные `Capabilities()` (`DialogAnswerMode`: `written_to_stdin` для Pi/Codex `respond`). Изменение корней песочницы в пилоте применяется перезапуском процесса.

## Обязательные тесты (`go test -race ./internal/driver/...`)

- На fake-CLI (`TestHelperProcess`):
  - **Тест `BeforeWrite`:** возврат ошибки из `BeforeWrite` гарантирует **0 байт** в stdin fake-CLI и `DeliveryOutcome{State: NotSent}`;
  - **Тест `onSpawned`:** возврат ошибки из `onSpawned` немедленно завершает процесс до отправки `initialize`;
  - **Тест `SIGKILL` владельца между `spawn` и записью lease (F1.1):** дочерний процесс гарантированно завершается (через `Pdeathsig` / закрытый pipe) и не остаётся висеть;
  - фрейм > 4 MiB, тройной параллельный `Close()`, классификация `NotSent` vs `Uncertain`, `StopTurn` до получения `turnId`.
