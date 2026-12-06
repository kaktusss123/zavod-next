# Мини-спека 02: SessionEngine, двухфазная доставка и EventBroker

**Волна:** Wave 1 (параллельно с 01, 03, 05)  
**Зона владения:** `internal/engine/`  
**Контракты:** реализует `domain.EngineService`; зависит ТОЛЬКО от `internal/domain` (`Store`, `HarnessDriver`, `WorkspaceInspector`).

## Цель

Реализовать машину состояний сессии с короткими критическими секциями, неблокирующим `Stop`, защитой `BeforeWrite` прямо перед записью в stdin, двухфазной доставкой, очисткой осиротевших процессов и брокером событий `shell`/`session` (публикация строго после SQLite-коммита).

## Требования

1. **Короткая сериализация + `BeforeWrite` guard + неблокирующий `Stop` (F1.2):**
   - Per-`sessionId` лок удерживается только на коротких переходах состояния, никогда во время CLI I/O.
   - При каждом `SendInput` / `Steer` / `RespondDialog` движок передаёт в драйвер `DeliveryGuard{LaunchAttemptID, DeliveryAttemptID, BeforeWrite}`.
   - `BeforeWrite` проверяет в памяти актуальность `activeLaunchID` и отсутствие `queuePaused`/`stopping` (для queue/send) **синхронно непосредственно перед записью в stdin**. Если за время подготовки прошёл `Stop`, `BeforeWrite` возвращает отказ → драйвер не пишет ни байта и возвращает `NotSent`.
   - `StopSession` немедленно ставит `queue_paused = true` в SQLite, отзывает `activeLaunchID` в памяти/SQLite и вызывает `StopTurn` / `Close` вне блокировки `SendInput`.
   - `PatchSession` с переходом архива сериализуется у владельца вместе с публикацией мутаций и при скрытии дополнительно проверяет текущее состояние сессии в памяти до записи в `Store`. Простаивающий прикреплённый процесс архивированию не мешает.
2. **Запуск и защита окна `spawn → lease` (F1.1):**
   - `Resume`: `ReserveLaunch` → `driver.Start(ctx, spec, onSpawned, sink)`.
   - Колбэк `onSpawned(lease)` вызывается сразу после `exec.Cmd.Start()` **до** открытия нативной сессии CLI и вызывает `Store.RecordRuntimeLease`. Если `stillValid == false`, возвращает `ErrLaunchSuperseded`, и драйвер немедленно убивает процесс.
   - На `Engine.Start(ctx)`: `MarkInflightUncertain()` + завершение всех процессов из `ListStaleLeases()` (проверка PID/PGID) до допуска новых `Resume`.
3. **Публикация событий строго после коммита (F2):**
   - Каждое возвращённое из `Store` событие `StreamEvent` публикуется в `EventBroker` **после** успешного коммита SQLite.
   - Наблюдения доставки (`deliveryEvidence`, формируемые через `domain.NewDeliveryEvidenceEvent`) поступают через `sink.OnEvent` с корневым потоком по умолчанию, принимаются только для действующего поколения запуска (`activeLaunchID`), проверяются хранилищем по точному адресу попытки и никогда не вызывают `handleRootTurnEvent` (не открывают и не закрывают ход, не меняют статус сессии).
   - Подписки `SubscribeShell` и `SubscribeSession(sessionID, afterEpoch, afterSeq)` полностью независимы; буфер подписчика ограничен (при переполнении → `ResyncRequired`).

## Обязательные тесты (`go test -race ./internal/engine/...`)

- **Тест удержания перед записью (F1.2):** удержать `mockDriver.SendInput` до вызова `guard.BeforeWrite`, вызвать `StopSession`, отпустить драйвер → проверить, что число фактических записей в stdin равно **0**, а статус попытки `not_sent`.
- `StopSession` возвращается за < 50ms, пока `mockDriver` заблокирован на 5 секунд, и ставит `queue_paused = true`.
- Гонка `Resume` vs `Delete`/`Stop` в окне `onSpawned`: `onSpawned` возвращает `ErrLaunchSuperseded`, опоздавший процесс получает `Close()`.
- Редактирование очереди `A → B` + повтор `intakeCommandId(A)`: возвращается квитанция `A`, в драйвер ровно один раз уходит `B`.
- Краш-инъекция до/после вызова драйвера (через `Failpoint`): после рестарта попытка остаётся `uncertain` без автоповтора.
- Интеграционная проверка с настоящим `internal/store` (SQLite) для `BeginDialogAnswer` и `ClaimNextQueuedForDispatch` (проверяется в Wave 3).
