# Мини-спека 03: JsonRpcStdioTransport и первый драйвер Gate 1

**Волна:** Wave 1 (параллельно с 01, 02, 05)  
**Зона владения:** `internal/driver/`  
**Контракт:** реализует `domain.HarnessDriver` и `domain.DriverSession` из `internal/domain`

## Цель

Построить единый переиспользуемый stdio-транспорт с защитой окна `spawn → lease` и синхронным `BeforeWrite` прямо под write-локом stdin, плюс реализовать **первый реальный драйвер для Gate 1 пилота** (`codex` или `pi`).

## Требования

1. **Общий `JsonRpcStdioTransport` (`internal/driver/transport/`):**
   - Супервизор запускает CLI с очищенным окружением (`scrubEnv`) в своей группе процессов (`Setpgid: true`). На Linux CLI получает `Pdeathsig: syscall.SIGKILL` при гибели супервизора.
   - **Закрытие окна аварии `spawn → lease` (F1.1):** сразу после запуска супервизора, до отправки протокольных сообщений в CLI, вызывается `onSpawned(RuntimeLease{PID, PGID, ProcessIdentity, StartedAt})`. На Linux `ProcessIdentity` включает UUID загрузки ядра. При ошибке `onSpawned` транспорт отправляет `SIGKILL` всей группе. При гибели владельца служебный канал закрывается, и супервизор завершает группу на Linux и macOS.
   - **Синхронный `BeforeWrite` (F1.2):** `WriteFrame(frame, guard.BeforeWrite)` захватывает `writeMu`, проверяет живость процесса, вызывает `guard.BeforeWrite()` и **без освобождения мьютекса** пишет байты в `stdin`. Если `BeforeWrite` вернул ошибку — в `stdin` не попадает ни одного байта, возвращается `DeliveryOutcome{State: NotSent}`.
   - Лимит NDJSON-фрейма **4 MiB**; идемпотентный `Close(ctx)` (`sync.Once`: `SIGTERM → 500ms → SIGKILL` по `-pgid`, безопасная обработка `EPERM`/`ESRCH`).
2. **Драйвер Gate 1 (`internal/driver/codex/` и/или `internal/driver/pi/`):**
   - Полный маппинг событий CLI в канонические `domain.NewStreamEvent` (thinking, text delta, tool calls с raw args/output для X-Ray, dialogs, turn_finished, нативные субагенты).
   - Точная классификация `DeliveryOutcome` (`Delivered | NotSent | Uncertain`) самим драйвером.
   - Корректное `StopTurn` у Codex в окне до получения `turnId` (отправка `turn/interrupt` сразу при приходе `turnId` или эскалация по таймауту).
   - Честные `Capabilities()` — все текущие драйверы (`pi`, `codex`, `agy`) для ответа на диалог сообщают максимум запись в процесс (`DialogAnswerMode: written_to_stdin`). Изменение корней песочницы в пилоте применяется перезапуском процесса.
3. **Ограничения реальных протоколов (протокольная логика остаётся в драйверах и не переносится в веб).**
   - **Codex** (`internal/driver/codex/`). По проводу в `turn/start` и `turn/steer` передаётся `clientUserMessageId` (`deliveryAttemptId`). Запрос `turn/start` не передаёт известный `turnId`, идентификатор хода становится известен из ответа или событий хода. Запрос `turn/steer` передаёт `expectedTurnId`. Уведомления `userMessage` сверяются по `threadId`, уже известному `turnId` и `clientId`, поэтому ранние события до привязки `turnId` пропускаются. Такое совпадение даёт только наблюдаемое место регистрации (`registered`) без доказательства выполнения.
   - **agy** (`internal/driver/agy/`). После основного `end_turn` возможно длительное ожидание. Код `agy_prompt_waiting_dialog` является локальной классификацией драйвера для точного RPC-отказа дополнительного запроса при ожидании ответа диалога. Это не код на проводе и не гарантия классификации любых ошибок при открытом диалоге.
   - **Pi** (`internal/driver/pi/`). После подтверждения уточнения (`acknowledged`) проверяется остаток во внутренней очереди через `get_state`, при этом нулевой остаток сам по себе не доказывает применения. При остатке (`left_pending`) либо неясности при завершении хода с уточнением (`uncertain`) изолируется именно живой процесс Pi до перезапуска (`NeedsRestart()` → `409` `conflict` с `details.reason=restart_required`), эта изоляция не обобщается на любые виды неопределённости у всех исполнителей. Перезапуск не снимает паузу очереди, он лишь позволяет отдельное осознанное возобновление. При нескольких попытках уточнения нельзя приписать остаток конкретному тексту, поэтому фиксируется `uncertain` с безопасным `errorCode`.

## Обязательные тесты (`go test -race ./internal/driver/...`)

- На fake-CLI (`TestHelperProcess`):
  - **Тест `BeforeWrite`:** возврат ошибки из `BeforeWrite` гарантирует **0 байт** в stdin fake-CLI и `DeliveryOutcome{State: NotSent}`;
  - **Тест `onSpawned`:** возврат ошибки из `onSpawned` немедленно завершает процесс до отправки `initialize`;
  - **Тест `SIGKILL` владельца между `spawn` и записью lease (F1.1):** дочерний процесс гарантированно завершается (через `Pdeathsig` / закрытый pipe) и не остаётся висеть;
  - фрейм > 4 MiB, тройной параллельный `Close()`, классификация `NotSent` vs `Uncertain`, `StopTurn` до получения `turnId`.
