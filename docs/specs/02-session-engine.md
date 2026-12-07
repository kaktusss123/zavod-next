# Мини-спека 02: SessionEngine, двухфазная доставка и EventBroker

**Волна:** Wave 1 (параллельно с 01, 03, 05)  
**Зона владения:** `internal/engine/`  
**Контракты:** реализует `domain.EngineService`; зависит ТОЛЬКО от `internal/domain` (`Store`, `HarnessDriver`, `WorkspaceInspector`).

## Цель

Реализовать машину состояний сессии с короткими критическими секциями, неблокирующим `Stop`, защитой `BeforeWrite` прямо перед записью в stdin, двухфазной доставкой, очисткой осиротевших процессов и брокером событий `shell`/`session` (публикация строго после SQLite-коммита).

## Требования

1. **Короткая сериализация + `BeforeWrite` guard + неблокирующий `Stop` (F1.2):**
   - Per-`sessionId` лок удерживается только на коротких переходах состояния, никогда во время CLI I/O.
   - При каждом `SendInput` / `Steer` / `RespondDialog` движок передаёт в драйвер `DeliveryGuard{LaunchAttemptID, DeliveryAttemptID, BeforeWrite, WithWriteAttempt, OnWriteStart}`.
   - `BeforeWrite` и `WithWriteAttempt` проверяют в памяти актуальность текущего запуска и хода (`activeLaunchID`, `stopGen`, отсутствие `stopping`) и отсутствие требования перезапуска **синхронно непосредственно перед записью в stdin**. Для автоматической передачи из очереди дополнительно требуется отсутствие `queuePaused`. Для ручного `send` отсутствие `queuePaused` требуется только если на старте отправки паузы не было (`wasPausedAtStart`), поэтому пользователь может явно отправить новый ход на уже существующей паузе. Если за время подготовки прошёл `Stop` или пауза появилась уже после старта запроса, запись отменяется до отправки первого байта, а драйвер возвращает `NotSent`.
   - `SteerSession` принимает только адресное уточнение с `expectedTurnId` (прямой ввод либо атомарный перенос `queuedMessage` по `(id, version)`). Отказ не запускает новый ход, не переводит сообщение в очередь и не снимает паузу.
   - `ResumeQueueGuarded` и `ResumeQueue` сначала проверяют `NeedsRestart()` живого процесса под `commitPublishMu` до вызова хранилища (`409` `conflict` с `details.reason=restart_required`). Затем `ResumeQueueGuarded` делегирует проверку курсора `(nodeEpoch, seq)`, активной паузы, отсутствия более новых событий `session`/`queue` и снятие паузы в одну транзакцию `Store.ResumeQueueGuarded`.
   - Если драйвер изолировал живой процесс (`NeedsRestart()`, например Pi после остатка или неясности уточнения), новая отправка, уточнение и возобновление очереди отклоняются с `409` `conflict` и `details.reason=restart_required`. Сам перезапуск процесса паузу очереди не снимает, он лишь убирает изоляцию и позволяет отдельное осознанное возобновление.
   - `StopSession` немедленно ставит `queue_paused = true` в SQLite, отзывает `activeLaunchID` в памяти и SQLite, и вызывает `StopTurn` / `Close` вне блокировки `SendInput`. Команды `Stop` и `Restart` применяются к процессу сессии в момент получения владельцем, см. [ARCHITECTURE.md](../ARCHITECTURE.md).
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
