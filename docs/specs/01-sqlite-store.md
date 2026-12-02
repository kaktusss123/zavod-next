# Мини-спека 01: SQLite Store (`modernc.org/sqlite` + `goose` + `sqlc`)

**Волна:** Wave 1 (параллельно с 02, 03, 05)  
**Зона владения:** `migrations/`, `sqlc.yaml`, `sqlc/`, `internal/gen/db/`, `internal/store/`  
**Контракт:** реализует `domain.Store` из `internal/domain`

## Цель

Построить надёжное, точечное, транзакционное хранилище на SQLite (WAL) с нулевым усилением записи и строгими гарантиями для 2-фазной доставки, очереди, диалогов, `launchAttemptId` и `runtime_leases`.

## Требования

1. **Конфигурация пулов:**
   - Драйвер `modernc.org/sqlite` (без CGO).
   - Прагмы на каждом соединении: `journal_mode=WAL`, `busy_timeout=5000`, `foreign_keys=ON`, `synchronous=NORMAL`.
   - Раздельные пулы: **writer (`MaxOpenConns(1)`)** для всех мутаций и **reader (`MaxOpenConns(4..8)`)** для чтений и снимков.
2. **Миграции (`goose`) и запросы (`sqlc`):**
   - Все таблицы из §6 [SPEC.md](../SPEC.md): `node_meta`, `sessions`, `runtime_leases`, `session_projects`, `streams`, `stream_events`, `queued_messages`, `dialogs`, `command_receipts`, `delivery_attempts`, `peers`, `auth_sessions`.
   - Внешние ключи с `ON DELETE CASCADE` на `session_id` (никаких «воскресших» записей очереди после удаления сессии).
   - Индексы по `(session_id, seq)`, `(stream_id, seq)`, `(session_id, position)` в `queued_messages`, `(command_id, operation, target_id)`.
3. **Ключевые транзакционные методы:**
   - `ListShellSnapshot` и `ReadSessionSnapshot` читают данные и `maxSeq` + `nodeEpoch` в **одной read-транзакции**.
   - `LookupReceipt` проверяет `(command_id, operation, target_id)` и сравнивает `body_hash` (при несовпадении возвращает `domain.ErrConflict`).
   - `BeginDialogAnswer`: **сначала** `LookupReceipt`, затем условный `UPDATE dialogs SET state='answering', answer_json=? WHERE request_id=? AND state='pending'` (0 строк → `domain.ErrConflict`) + вставка `delivery_attempts(state='dispatching')`.
   - `ReserveLaunch` / `CommitLaunchStarted`: атомарно инкрементируют `active_launch_id` и проверяют, что запись не отозвана `Stop`/`Delete`.
   - `MarkInflightUncertain`: при старте сервера переводит все висящие `dispatching` и `answering` в `uncertain`, а `running`/`stopping` сессии — в `interrupted`.

## Обязательные тесты (`go test -race ./internal/store/...`)

- **Триггер-тест на точечную запись:** в таблице `queued_messages` 500 записей; редактирование одной вызывает ровно **1 `AFTER UPDATE`** (а не 500).
- **Тест `DeleteSession`:** каскадно удаляет `queued_messages`, `streams`, `stream_events`, `dialogs`, `delivery_attempts`, `session_projects` в одной транзакции.
- **Тест `LookupReceipt` + `body_hash`:** совпадение возвращает квитанцию, изменение тела → `ErrConflict`.
- **Тест диалога:** повтор с тем же `command_id` после выхода из `pending` возвращает квитанцию; новый `command_id` после `CancelDialog` → `ErrConflict`.
- **Тест `ReserveLaunch` vs `DeleteSession`:** `CommitLaunchStarted` возвращает `stillValid=false`, если между резервом и коммитом прошёл `Delete` или `Stop`.
- **Конкурентный стресс-тест под `-race`:** параллельные чтения и записи не дают `SQLITE_BUSY`.
