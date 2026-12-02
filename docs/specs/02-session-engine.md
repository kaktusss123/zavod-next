# Мини-спека 02: SessionEngine, двухфазная доставка и EventBroker

**Волна:** Wave 1 (параллельно с 01, 03, 05)  
**Зона владения:** `internal/engine/`  
**Контракты:** зависит ТОЛЬКО от `internal/domain` (порты `Store`, `HarnessDriver`, `WorkspaceInspector`). Никаких импортов HTTP/WS/SQLite/CLI.

## Цель

Реализовать сердце `zavod-next`: машину состояний сессии с одним владельцем переходов, неблокирующим `Stop`, двухфазной доставкой, управлением очередью, диалогами, восстановлением после краша и брокером событий `shell`/`session` с backpressure.

## Требования

1. **Короткая сериализация переходов + неблокирующий `Stop`:**
   - Per-`sessionId` лок удерживается **только на коротких переходах состояния** (SQLite + обновление in-memory таблицы активных сессий) и **никогда** во время вызова `DriverSession.Start`, `SendInput`, `Steer`, `RespondDialog`.
   - `Stop(ctx, sessionID)` немедленно ставит `queue_paused = true`, отзывает `active_launch_id` (чтобы параллельный `Resume` убил опоздавший процесс!) и вызывает `DriverSession.StopTurn` / `Close`.
2. **Двухфазная доставка ввода, очереди и диалогов:**
   - Приём ввода разделяет `intakeCommandId` (неизменяем) и `deliveryAttemptId` (создаётся на конкретную `(queueId, version)` перед записью в CLI).
   - Фаза 1 (`BeginDelivery`) → вызов драйвера вне лока → Фаза 2 (`FinishDelivery`: `Delivered | NotSent | Uncertain`).
   - Краш-хук для тестов (опциональный инъекционный интерфейс `Failpoint` на границах до/после вызова драйвера).
   - Диалоги: порядок проверки строго `LookupReceipt` → валидация ответа по схеме → `BeginDialogAnswer` → `DriverSession.RespondDialog` → `FinishDialogAnswer`.
3. **Запуск и очистка после аварии (`SIGKILL`):**
   - При `Engine.Start(ctx)`: `MarkInflightUncertain()` + обход `ListStaleLeases()` с завершением осиротевших `pgid` до допуска новых `Resume`.
   - При `Engine.Shutdown(ctx)`: мягкая остановка всех живых `DriverSession.Close` и пометка незавершённых ходов `interrupted`.
4. **EventBroker с независимыми каналами `shell` и `session`:**
   - Подписка на `session(sessionID, afterSeq)`: сначала регистрация буферизированного канала подписчика (жёсткий лимит, например 256 кадров), затем чтение `ReadSessionSnapshot` / `ReadEventsAfter`, затем слив только `seq > snapshotSeq`.
   - При переполнении буфера подписчика — немедленное закрытие подписки с сигналом `resync_required` (защита от OOM на медленных клиентах).

## Обязательные тесты (`go test -race ./internal/engine/...` на моках)

- `Stop` срабатывает за < 50ms, пока `mockDriver.SendInput` заблокирован на 5 секунд, и ставит очередь на паузу.
- Гонка `Resume` vs `Delete` и `Resume` vs `Stop`: опоздавший `mockSession` получает `Close()` и не попадает в активные процессы.
- Редактирование очереди `A → B` + повтор исходного `intakeCommandId(A)`: возвращается квитанция `A`, в драйвер ровно один раз уходит `B`.
- Инъекция сбоя до/после `mockDriver.SendInput`: при рестарте движка попытка становится `uncertain` и не переотправляется автоматически.
- Повтор `RespondDialog` с тем же `commandId` после `answered` возвращает сохранённую квитанцию; с новым `commandId` → `ErrConflict`.
- Медленный подписчик `EventBroker` получает `resync_required` без блокировки остальных подписчиков и без утечки горутин.
