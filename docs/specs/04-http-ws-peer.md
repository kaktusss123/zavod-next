# Мини-спека 04: HTTP API, WebSocket `/api/ws`, Peer Hub/Node Tunnel и Auth

**Волна:** Wave 2  
**Зона владения:** `internal/transport/`  
**Контракты:** реализует сгенерированный OpenAPI-сервер (`internal/gen/api`), вызывает `domain.EngineService` и `domain.AuthPeerStore`.

## Цель

Тонкий декларативный транспортный слой: HTTP REST на `chi`, единый WebSocket `/api/ws`, stateless Peer Hub/Node туннель (с восстановлением открытых лент без перезагрузки страницы) и однопользовательская авторизация/pairing.

## Требования

1. **HTTP REST (`internal/transport/http/`):**
   - Строго по матрице §2 [ARCHITECTURE.md](../ARCHITECTURE.md) и `api/openapi.yaml`.
   - Точное разделение ошибок Hub → Peer: `domain.ErrNodeOffline → 503 node_offline` (до пересылки) vs `domain.ErrPeerUncertain → 502 peer_outcome_uncertain` (туннель упал после пересылки команды).
   - Раздача встроенного фронтенда через переданный из `cmd/zavod` `fs.FS` (сама директива `go:embed` живёт в Wave 3).
2. **WebSocket `/api/ws` (`internal/transport/ws/`):**
   - Подписывается на локальный `domain.EngineService` (`SubscribeShell` / `SubscribeSession`) и на удалённые ноды через `PeerRouter`.
   - Необязательные поля истории доставки (`MessageEventPayload`: `inputMode`, `commandId`, `queueMessageId`; `TurnEventPayload`: `deliveryEvidence`; `DialogEventPayload`: `commandId`, `deliveryAttemptId`) переносятся через `convert.StreamEventToAPI`, WS-снимки/страницы/живые события и прозрачный `PayloadJSON` peer-туннеля с сохранением совместимости со старыми записями и узлами без этих полей.
   - Ошибка открытия локальной или удалённой сессии передаётся кадром `session.subscription_error(subId, nodeId, sessionId, code)`. Подписка на офлайн-ноду открывается повторно на том же браузерном WS при её возврате.
   - Жёсткий лимит исходящего буфера (backpressure): переполнение закрывает только медленного клиента с `resync_required`.
3. **Peer Tunnel и восстановление открытой ленты (F2):**
   - Нода держит исходящий WSS-туннель к Hub (`/api/peer/connect`) с backoff; Hub мультиплексирует REST-прокси и подписки `shell`/`session` без сохранения чужих данных в свою SQLite.
   - Условное архивирование `guardedArchive` пересылается отдельным RPC-методом `guarded_archive` без поля `archived` для явного отказа старого узла с `400`, см. [ARCHITECTURE.md](../ARCHITECTURE.md). Hub проверяет в ответе `ArchiveRevision >= 1` и ожидаемое значение `ArchivedAt`; старый сервер новые запреты архива не обеспечивает.
   - Маршруты восстановления первой отправки (`known-projects`, `creation-receipts`, `input-receipts`, `GET` и `PUT` для `uploads/{attachmentId}`) проксируются на владеющий узел при наличии `NodeInfo.supportsFirstSendRecovery` и возвращают `400` на старом узле без этой поддержки, см. [ARCHITECTURE.md](../ARCHITECTURE.md) и [api/openapi.yaml](../../api/openapi.yaml).
   - Адресная доставка (`POST .../steer`, версионные `PATCH|DELETE .../queue/{msgId}/versions/{version}`) проксируется при наличии `NodeInfo.supportsGuardedDelivery`, а защищённое возобновление очереди (`POST .../queue/resume-guarded`) — при наличии `NodeInfo.supportsGuardedResume`. Без нужного флага Hub отвечает `400`, без тихого отката на прежние маршруты без проверки версии, ожидаемого хода или курсора. При `409` `conflict` проксируется `details.reason` (включая `restart_required`), при этом старые узлы могут не передавать `details.reason`.
   - **Восстановление при переподключении ноды (когда браузерный WS не рвался):** при возврате туннеля ноды `N` Hub:
     1. запрашивает и рассылает свежий `shell.snapshot(N, nodeEpoch, seq, items)` + `node.status(N, online)`;
     2. для каждой уже открытой браузерной подписки `session(subId, nodeId=N, sessionId)` перевыпускает подписку на `N` и отправляет свежий `session.snapshot` (либо `session.resync_required(reason="node_reconnected")`), чтобы офисные ходы и правки очереди появились в том же окне браузера **без перезагрузки страницы**.
4. **Auth & Pairing (`internal/transport/auth/`):**
   - Использует `domain.AuthPeerStore`. Loopback доверен без токена; LAN/WireGuard поддерживает `trusted-lan` или скользящую долгоживущую revocable `HttpOnly` cookie; pairing нод через `invite → join → peer key → revoke`.

## Размеры сообщений Peer

При обмене `hello` и `hello.ack` стороны согласуют `binaryFrames` для двоичных сообщений и `historyPages` для постраничной передачи истории. `historyPages` требует `binaryFrames`. Браузер запрашивает постраничный режим в `subscribe.session` и подтверждает каждую полученную страницу. Hub передаёт подтверждение ноде, после чего она отправляет следующую страницу. Общего лимита в 128 МиБ на постраничную историю нет.

Нода освобождает подключение SQLite до ожидания подтверждения страницы. Для временных файлов с исходным состоянием действует общий лимит в 1 ГиБ на хранилище ноды. При исчерпании лимита подписка завершается с `payload_too_large`. Страницы журнала читаются отдельно и в этот лимит не входят.

Удаление сессии завершает её подписки адресным `session.subscription_error` с кодом `not_found`, в том числе при ожидании подтверждения страницы. Браузер отбрасывает незавершённый снимок без продвижения курсора.

С `binaryFrames` файл до 25 МиБ пересылается без base64. Если постраничный режим недоступен или браузер его не запросил, двоичный протокол разбивает снимок сессии или догоняющий пакет событий на части до 1 МиБ полезных данных. Hub собирает до 128 МиБ закодированных данных на одну подписку и резервирует до 256 МиБ суммарно на сборку начальных пакетов. Превышение лимита затрагивает запросившую подписку. Без `binaryFrames` действует лимит JSON в 32 МиБ на сообщение.

## Обязательные тесты (`go test -race ./internal/transport/...`)

- **Сквозной 2-нодовый тест с одним открытым браузерным WS (F2):** клиент держит открытый WS на Hub и подписан на `shell` + `session(work-mac, S)` → рвётся **только** peer-туннель `work-mac` → на локальном сервере `work-mac` выполняется новый ход и правка очереди → туннель возвращается → клиент на том же WS **без переподключения** получает и обновлённый `shell`, и новый ход + правку очереди в открытой ленте `S`.
- Тест ошибок Hub → Peer: отказ до пересылки даёт `503 node_offline`; обрыв туннеля во время обработки команды даёт `502 peer_outcome_uncertain`.
- Тест медленного WS-подписчика и тест `invite → join → connect → revoke → 401`.
