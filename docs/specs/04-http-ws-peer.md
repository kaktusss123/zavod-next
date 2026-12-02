# Мини-спека 04: HTTP API, WebSocket `/api/ws`, Peer Hub/Node Tunnel и Auth

**Волна:** Wave 2 (после заморозки контрактов Wave 0 и интерфейсов `engine`)  
**Зона владения:** `internal/transport/`  
**Контракты:** реализует сгенерированный OpenAPI-сервер (`internal/gen/api`), `domain.NodeRouter` и CLI-команды pairing; вызывает `engine` и `workspace` только через порты `internal/domain`.

## Цель

Тонкий, декларативный транспортный слой (без 990-строчных `if`-простыней): HTTP REST на `chi`, единый мультиплексированный WebSocket `/api/ws`, stateless Peer Hub/Node туннель и простая однопользовательская авторизация/pairing.

## Требования

1. **HTTP REST (`internal/transport/http/`):**
   - Декларативная таблица роутов на `chi` строго по `api/openapi.yaml` (все эндпоинты с `{nodeId}`).
   - Единое сопоставление ошибок `domain.ErrConflict → 409`, `domain.ErrNotFound → 404`, `domain.ErrNodeOffline → 503`, `domain.ErrForbidden → 403`.
   - Раздача встроенного фронтенда через `embed.FS` с SPA fallback.
2. **WebSocket `/api/ws` (`internal/transport/ws/`):**
   - Поддерживает независимые подписки `subscribe.shell(cursorsByNode)` и `subscribe.session(subId, nodeId, sessionId, afterEpoch, afterSeq)`.
   - Каждая исходящая очередь WS имеет жёсткий лимит кадров/байт (backpressure): при переполнении соединение закрывается с причиной `resync_required`, без блокировки брокера.
   - Ping/Pong heartbeat и чистая отписка всех ресурсов при закрытии сокета.
3. **Peer Tunnel (`internal/transport/peer/`):**
   - **Режим ноды (`work-mac`):** держит постоянный исходящий WSS-туннель к Hub (`/api/peer/connect`) с экспоненциальным backoff при обрыве, авторизуется долгоживущим peer-ключом.
   - **Режим Hub (`home-vm`):** принимает туннели от спаренных нод, регистрирует их в `PeerRouter` (online/offline), прозрачно проксирует REST-вызовы и WS-подписки `shell`/`session` на нужную ноду, **не сохраняя копии чужих сессий в свою SQLite**.
   - При подключении/реконнекте ноды Hub запрашивает её свежий `shell.snapshot(nodeId, nodeEpoch, seq, items)` и рассылает браузерам только срез этой ноды; при разрыве шлёт `node.status(nodeId, offline)`.
4. **Auth & Pairing (`internal/transport/auth/`):**
   - Loopback (`127.0.0.1` / `::1`) доверен без токена по умолчанию.
   - Режим LAN/WireGuard: настраиваемый флаг `trusted-lan` (как в v1) или `cookie-auth` (долгоживущая скользящая revocable `HttpOnly; SameSite=Lax` сессия в таблице `auth_sessions`, выдаётся через одноразовый `auth link`).
   - Pairing нод: `peer invite` (одноразовый токен с TTL) → `peer join` (обмен на долгоживущий отзываемый peer-ключ в таблице `peers`).

## Обязательные тесты (`go test -race ./internal/transport/...`)

- 2-нодовый in-process тест (Hub + Remote Node на `httptest.Server`):
  - создание и продолжение сессии на удалённой ноде через Hub;
  - разрыв туннеля → Hub возвращает `503 node_offline` и шлёт `node.status(offline)`, локальный HTTP удалённой ноды продолжает принимать команды;
  - рестарт Hub + возврат туннеля → клиент получает свежий `shell.snapshot` удалённой ноды с её новыми ходами без дублей.
- Тест медленного WS-клиента: переполнение буфера закрывает только этого клиента без утечки горутин.
- Тест pairing: `invite → join → connect → revoke → 401`.
