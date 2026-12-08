# Мини-спека 01: SQLite Store (`modernc.org/sqlite` + `goose` + `sqlc`)

**Волна:** Wave 1 (параллельно с 02, 03, 05)  
**Зона владения:** `migrations/`, `sqlc.yaml`, `sqlc/`, `internal/gen/db/`, `internal/store/`  
**Контракты:** реализует `domain.Store` и `domain.AuthPeerStore` из `internal/domain`

## Цель

Построить точечное транзакционное хранилище на SQLite (WAL) с нулевым усилением записи и атомарными границами для квитанций, диалогов, очереди, `launchAttemptId`, `runtime_leases` и `peers`/`auth_sessions`.

## Требования

1. **Конфигурация пулов:** `modernc.org/sqlite`, прагмы `WAL`, `busy_timeout=5000`, `foreign_keys=ON`, `synchronous=NORMAL`; раздельные пулы **1 writer** + **N readers**.
2. **Миграции (`goose`) и запросы (`sqlc`):** все таблицы §6 [SPEC.md](../SPEC.md) с `ON DELETE CASCADE` по `session_id` и индексами `(session_id, seq)`, `(stream_id, seq)`, `(session_id, position)`, `(command_id, operation, target_id)`.
3. **Ключевые атомарные транзакции (закрытие F1.3 и F2):**
   - `BeginDialogAnswer` выполняется в **одной** SQLite-транзакции.
     - Сначала сверяется существующая квитанция по `(command_id, op, target_id)` с обязательной проверкой `receipt.SessionID == req.SessionID`. Чужие квитанции игнорируются, а другое значение `body_hash` в своей сессии возвращает `ErrConflict`.
     - Для нового ответа до смены состояния проверяются состояние `pending` и форма ответа по схеме. Для исчерпывающей схемы разрешений `x-zavod-permission` проверяется точное совпадение с единственным `const` в `anyOf` и `availableDecisions`. Допускается перестановка ключей объекта при строгом совпадении порядка массива, пробелов в строках и числового токена, без прежнего исключения для составного отказа `denied.rejection`. Неверный ответ отклоняется без записи и оставляет диалог в `pending`.
     - После успешной проверки транзакция атомарно вставляет записи `command_receipts` и `delivery_attempts(dispatching)` и выполняет `UPDATE dialogs SET state='answering', answer_json=? WHERE request_id=? AND session_id=? AND state='pending'` (при 0 изменённых строк возвращается `ErrConflict`).
     - События начала ответа диалога (`BeginDialogAnswer`) и обычного пути завершения (`FinishDialogAnswer` по `DialogAnswerLease`, включая `answered`, неуспех `failed` и неопределённость `uncertain`) записывают необязательные `commandId` и `deliveryAttemptId` в `DialogEventPayload`. Независимая отмена, `Stop` и аварийное восстановление без команды их не приписывают.
   - `BeginDirectInput` и `ClaimNextQueuedForDispatch` заполняют на исходном пользовательском `MessageEventPayload` с `deliveryAttemptId` необязательные поля корреляции `inputMode`, `commandId`, `queueMessageId` и сохранённые настройки сессии (`SavedSettings`) в транзакции фактического приёма или извлечения из очереди, не меняя ключи идемпотентности, хеши и `deliveryState`. При обычном извлечении из очереди в `commandId` записывается исходный `intakeCommandId`, а при атомарном переносе из очереди в уточнение `BeginDirectInput` в той же транзакции проверяет и снимает указанную версию `queuedMessage` и записывает собственный `commandId` команды переноса вместе со ссылкой `queueMessageId`.
   - `FinishDelivery` возвращает все записанные в транзакции события (`[]StreamEvent`) в порядке `seq`, исключая пропуск промежуточного номера при ошибке дочитывания.
   - `UpdateQueuedMessageVersion` и `DeleteQueuedMessageVersion` выполняют правку и удаление только при точном совпадении `expectedVersion` на владельце и возвращают `ErrConflict` при гонке или захвате.
   - `ResumeQueueGuarded` в одной транзакции записи проверяет совпадение `nodeEpoch`, диапазон `1 <= seq <= last_seq`, активную паузу `queue_paused == 1` и отсутствие более новых событий `session` или `queue` этой сессии после `seq`. Повторный `Stop` на паузе пишет событие `session` и делает старый запрос возобновления непригодным, в том числе после перезапуска.
   - `AppendEvents` принимает независимые факты наблюдения доставки (`TurnEventPayload` с `status=started`, без `deliveryState`, с валидным `deliveryEvidence` и безопасным `errorCode`) только при точном совпадении `session`/`stream`/`turn`/`attempt` с `delivery_attempts` и исходной записью `GetMessageEventTurnByAttempt`. Повторные наблюдения `deliveryEvidence=registered` для той же попытки дедуплицируются в той же транзакции записи после проверки адреса по индексированной границе `seq` исходного сообщения (сохраняется первое наблюдение, пропуск дубля не выделяет `seq` и не публикует событие). Эти события не меняют `delivery_attempts`, не восстанавливают архив, не влияют на `session_result_projections` и исключены из поиска открытого хода при аварийном восстановлении (`MarkInflightUncertain`).
   - `ClaimNextQueuedForDispatch` в **одной** SQLite-транзакции: проверяет `sessions.queue_paused == 0`, выбирает первую `queued` запись с её `(id, version, text)`, переводит её в `dispatching` и вставляет `delivery_attempts(dispatching)`.
   - Каждая видимая мутация (`PatchSession`, `EnqueueMessage`, `UpdateQueuedMessage`, `DeleteQueuedMessage`, `SetQueuePaused`, `AttachProject`, `DetachProject`, `OpenDialog`, `FinishDialogAnswer`, `FinishDelivery`) пишет событие в `stream_events` в той же транзакции, продвигая `session.seq`.
   - Дельта оболочки читает сводку одной сессии по её ID через ту же SQL-проекцию (`shell_session_summaries` + `session_result_projections`), что и полный снимок. Проекция результата обновляется в одной транзакции с записью событий корневого потока и синхронизируется при открытии БД (обычная смена версий и восстановление ответа после записи старой версией проверены на прежней базе).
   - `PatchSession` проверяет политику архива (`ArchivePolicy`: блокировки `dialog > delivery > running > queue` и `requiresConfirmation`), сверяет `expectedRevision` для `guardedArchive` и возвращает `ArchiveRevision = ev.Seq` при изменении состояния архива.
   - `ListShellSnapshot` и `ReadSessionSnapshot` читают данные и `maxSeq` + `nodeEpoch` в одной read-транзакции.
   - `ReserveLaunch` / `RecordRuntimeLease` атомарно проверяют `active_launch_id` и `deleted_at IS NULL`.
   - Полная реализация `domain.AuthPeerStore` (`peers`, `peer_invites`, `auth_sessions`).

## Обязательные тесты (`go test -race ./internal/store/...`)

- Триггер-тест: изменение 1 элемента очереди из 500 вызывает ровно **1 `AFTER UPDATE`**.
- `DeleteSession` каскадно удаляет все зависимые таблицы в 1 транзакции.
- `BeginDialogAnswer`: повтор с тем же `command_id` после сбоя возвращает вставленную квитанцию (не `409`); новый `command_id` после `CancelDialog` → `ErrConflict`.
- `ClaimNextQueuedForDispatch`: при `queue_paused=1` возвращает `nil`; при правке `A→B` выдаёт версию `B` и не даёт забрать ту же запись повторно.
- `RecordRuntimeLease` возвращает `stillValid=false`, если между `ReserveLaunch` и записью lease прошёл `Delete`/`Stop`.
- Конкурентный стресс-тест чтения/записи под `-race` без `SQLITE_BUSY`.
