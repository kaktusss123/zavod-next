# Архитектура и контракты модулей `zavod-next`

Этот документ фиксирует **границы пакетов, направление зависимостей, матрицу операций и межмодульные Go-контракты** для параллельной разработки в Swarm. Агенты Swarm работают строго внутри своего пакета и соблюдают контракты без самовольного изменения чужих интерфейсов.

---

## 1. Структура репозитория и Clean Architecture

```text
zavod-next/
├── api/
│   └── openapi.yaml              # ЕДИНЫЙ контракт REST + WS-схем (Contract 0)
├── migrations/                   # Goose SQL-миграции (SQLite WAL)
├── sqlc/                         # SQL-запросы для sqlc
├── cmd/zavod/                    # Точка входа CLI + composition root (Wiring)
├── internal/
│   ├── domain/                   # Слой 1: чистые типы, ошибки, порты (0 внешних I/O)
│   ├── engine/                   # Слой 2: SessionEngine, брокер, 2-фазная доставка, очередь
│   ├── store/                    # Адаптер: SQLite WAL (modernc) + sqlc (1 writer / N readers)
│   ├── driver/                   # Адаптер: JsonRpcStdioTransport + pi / codex / agy
│   ├── workspace/                # Адаптер: папка сессии, os.OpenRoot, agent-kit, git diff
│   ├── transport/                # Адаптер: HTTP (chi), WS /api/ws, Peer Hub/Node Tunnel, Auth
│   └── gen/                      # Сгенерированные Go-типы из api/openapi.yaml и sqlc
└── web/                          # Vite + Svelte 5 + Tailwind v4 + Bits UI + TanStack Virtual
    ├── embed.go                  # go:embed dist (владелец: Wave 3 интегратор)
    └── src/
        ├── gen/                  # Сгенерированные TS-типы из api/openapi.yaml
        ├── stores/               # Тонкие WS-сторы на рунах Svelte 5 (shell, session, nodes)
        └── components/           # Sidebar, Inline X-Ray Feed, Right Inspector (Workspace/Diff)
```

### Граф зависимостей (проверяется `golangci-lint` `depguard`)

```text
              ┌─────────────────────────────────────────┐
              │               cmd/zavod                 │ (composition root)
              └─────┬──────┬───────┬─────────┬──────────┘
                    ▼      ▼       ▼         ▼
             transport  store   driver   workspace
                 │        │       │          │
                 ▼        ▼       ▼          ▼
               engine ───────────────────────┘ (через порты domain)
                 │
                 ▼
               domain   (НОЛЬ импортов из store/driver/transport/workspace/gen)
```

---

## 2. Матрица операций пилота (`api/openapi.yaml`)

Сессионные маршруты адресуются через `{nodeId}`. Старые локальные маршруты также принимают алиас `local`. Адресная команда использует только настоящий ID владельца и его эпоху.

| Операция | Метод и путь | Ключевые статусы и семантика |
|---|---|---|
| Список нод | `GET /api/nodes` | `200` (локальная нода и подключённые peer-ноды, `online\|offline`, `nodeEpoch`, `capabilities`, флаги `supportsCommandIntake`, `supportsFirstSendRecovery`, `supportsGuardedDelivery`, `supportsGuardedResume`, `supportsProjectDiscovery`, `supportsServerSnooze`, `supportsServerSearch`, `supportsNodeSettings`) |
| Принять команду / сверить квитанцию | `POST\|GET /api/nodes/{nodeId}/commands/{nodeEpoch}/{commandId}` | Типизированная операция в POST. GET читает принятие и известный результат по UUID, в том числе после удаления цели. Изменённое намерение по занятому UUID возвращает `409`. GET `404` относится к моменту чтения |
| Принять файл | `PUT /api/nodes/{nodeId}/commands/{nodeEpoch}/{commandId}/uploads/{id}/{attachmentId}` | Подготовить и синхронизировать файл перед фиксацией. По квитанции узнать готовность того же вложения. Повтор изменённых байтов или другой цели даёт `409` |
| Известные проекты и каталог | `GET /api/nodes/{nodeId}/known-projects`, `GET /api/nodes/{nodeId}/project-catalog`, `GET /api/nodes/{nodeId}/fs/dirs`, `POST /api/nodes/{nodeId}/projects/clone` | `known-projects` читает сохранённые записи без обхода диска; `project-catalog` и `fs/dirs` обслуживают project picker и навигацию каталогов на узле; `projects/clone` атомарно клонирует Git-репозиторий через временный sibling-каталог с жёстким списком разрешённых протоколов и защитой от гонок (`409`) |
| Файлы для `@` и команды `/` | `GET /api/nodes/{nodeId}/projects/files`, `GET /api/nodes/{nodeId}/sessions/{id}/files`, `GET /api/nodes/{nodeId}/commands` | Ограниченный обход файлов проектов/worktree для автодополнения `@` и живой каталог слэш-команд, скиллов и промптов активного харнеса (`agy`, `codex`, `pi`) |
| Интеграция CRQ (GitHub / GitLab) | `GET /api/nodes/{nodeId}/forge/status`, `PUT /api/nodes/{nodeId}/forge/config`, `POST /api/nodes/{nodeId}/forge/auth/login\|logout` | Диагностика, настройка прокси/хостов и авторизация локальных `gh`/`glab` на узле, опрос и кэширование PR/MR и статуса CI |
| Серверный Snooze | `PATCH /api/nodes/{nodeId}/sessions/{id}` (`snooze`) | Запись/снятие откладывания в SQLite (`timed` с полем `until` / `forever` / `none`), серверный таймер пробуждения, автопробуждение при `waiting_input`/`error` и доставка через `shell.snapshot`/`shell.delta` |
| Полнотекстовый поиск | `GET /api/nodes/{nodeId}/search` | Серверный SQLite FTS5 поиск по заголовкам и финализированным сообщениям всех сессий узла (включая архивные) с исключением закрытых дочерних потоков и секрет-маркеров |
| Версионные настройки узла | `GET\|PUT /api/nodes/{nodeId}/settings` | Синхронизируемые между браузерами настройки узла с CAS по `expectedVersion` (`409 Conflict` при гонке): ширина ленты, уведомления в фоне, режимы по умолчанию и правила `allow`/`deny` разрешений по средам |
| Сверка создания | `GET /api/nodes/{nodeId}/creation-receipts/{commandId}` | Поиск квитанции создания сессии по `commandId`. Ответ `404` означает лишь отсутствие записи на момент запроса |
| Создать сессию | `POST /api/nodes/{nodeId}/sessions` | `Idempotency-Key`, статусы `201`/`200` (повтор), `409` (другой `body_hash`), `503 node_offline`, `502 peer_outcome_uncertain` |
| Изменить сессию / архив | `PATCH /api/nodes/{nodeId}/sessions/{id}` | Переименование, модель, thinking, permissionMode, условный переход архива `guardedArchive` с `action: hide\|restore`, `expectedRevision` и `confirm` только для `hide`, либо устаревшее `archived`. `guardedArchive` несовместим с метаданными и `archived` → `400`. На обновлённом узле устаревшее `archived` проходит ту же политику, `archived: true` при блокировке или предупреждении → `409`. Пишет событие в `stream_events`, продвигает `seq`, при смене архива возвращает `archiveRevision`. Конфликт версии, блокировка или неподтверждённое предупреждение → `409` |
| Удалить сессию | `DELETE /api/nodes/{nodeId}/sessions/{id}` | `200` (необратимое удаление в 1 tx через `ON DELETE CASCADE`, отзывает `active_launch_id`, для обратимого закрытия задачи в архив не используется) |
| Отправить ввод | `POST /api/nodes/{nodeId}/sessions/{id}/input` | `Idempotency-Key`, режимы `send`, `queue` и устаревший `steer` без сверки `expectedTurnId` клиента для прежних клиентов (возможность уточнения проверяется на владельце). Поля `expectedTurnId` и `queuedMessage` отклоняются с `400`. Возможны `409`, `413`, `503 node_offline`, `502 peer_outcome_uncertain` |
| Адресное уточнение | `POST /api/nodes/{nodeId}/sessions/{id}/steer` | `Idempotency-Key`, требует `expectedTurnId` и либо `text`/`attachments`, либо `queuedMessage` (`id`, `version`) для атомарного переноса из очереди. Отказ `409` не запускает новый ход, не переводит в очередь и не снимает паузу. При отсутствии `supportsGuardedDelivery` Hub отвечает `400` |
| Сверка прямого ввода | `GET /api/nodes/{nodeId}/sessions/{id}/input-receipts/{commandId}` | Поиск квитанции прямого ввода (`send`, `steer`, перенос из очереди) и его `deliveryState`. Подтверждает приём сервером, для постановки в очередь (`queue`) неприменим |
| Правка / удаление очереди (старый маршрут) | `PATCH\|DELETE /api/nodes/{nodeId}/sessions/{id}/queue/{msgId}` | Остаётся для прежних клиентов без проверки версии. `PATCH` увеличивает `version`, сохраняет `intake_command_id` и пишет событие в `stream_events` |
| Версионная правка / удаление очереди | `PATCH\|DELETE /api/nodes/{nodeId}/sessions/{id}/queue/{msgId}/versions/{version}` | Проверяет точное совпадение `version` на владельце, при гонке или захвате возвращает `409`. При отсутствии `supportsGuardedDelivery` Hub отвечает `400` |
| Снять очередь с паузы (старый маршрут) | `POST /api/nodes/{nodeId}/sessions/{id}/queue/resume` | Снятие паузы без привязки к курсору для прежних клиентов. Владелец проверяет `NeedsRestart()` живого процесса до вызова хранилища, но задержанный запрос может снять более новую паузу |
| Защищённое снятие паузы | `POST /api/nodes/{nodeId}/sessions/{id}/queue/resume-guarded` | Движок под `commitPublishMu` до вызова хранилища проверяет `NeedsRestart()` живого процесса. Далее хранилище в одной транзакции записи проверяет `nodeEpoch`, диапазон `1 <= seq <= last_seq`, активную паузу, отсутствие более новых событий `session`/`queue` этой сессии и снимает паузу. Новый UI использует только этот маршрут |
| Остановить процесс | `POST /api/nodes/{nodeId}/sessions/{id}/stop` | Немедленная команда процессу сессии при получении владельцем. Ставит `queue_paused = true`, отзывает `active_launch_id`, прерывает CLI вне лока, открытые диалоги могут отмениться |
| Перезапустить процесс | `POST /api/nodes/{nodeId}/sessions/{id}/restart` | Немедленная замена CLI на текущие корни проектов и сохранённые настройки на момент обработки. Сохраняет паузу очереди, не пересылает ввод и `PATCH`, не создаёт пользовательский ход. При неприостановленной очереди после успешной замены проверяет обычную возможность отправки ожидающего |
| Ответить на диалог | `POST /api/nodes/{nodeId}/sessions/{id}/dialogs/{requestId}` | `Idempotency-Key`, сначала проверка квитанции, затем валидация формы ответа и переход `pending → answering` в 1 tx. Для исчерпывающей схемы разрешений неверный ответ отклоняется до захвата без записи. Статусы `400`, `409`, `502 peer_outcome_uncertain` |
| Прикрепить / открепить проект | `POST\|DELETE /api/nodes/{nodeId}/sessions/{id}/projects`, `CommandIntake` (`attach_project`, `detach_project`) | Обновляет `session_projects` (каждая привязка получает уникальный `binding_id`), переписывает `workspace.json` в одну сторону, пишет событие в `stream_events`. Через `CommandIntake` открепление адресуется строго по `bindingId` внутри транзакции записи, поэтому задержанное снятие старой привязки не удаляет новый одноимённый проект |
| Просмотр воркспейса | `GET /api/nodes/{nodeId}/sessions/{id}/workspace` | Проекты, ветки, статус `agent-kit`, флаг `sandbox_restart_required`; `Cache-Control: no-store`. После I/O повторно сверяет существование сессии и актуальные привязки, исключая отозванные или перепривязанные проекты |
| Локальный и веточный diff | `GET /api/nodes/{nodeId}/sessions/{id}/diff` | `git diff` по прикреплённым проектам в режимах `working`, `commits` (`base..HEAD`), `branch` (`base..working` + untracked) и одиночный `commit` (дозагрузка скрытого контекста вокруг ханков выполняется через `GET .../file?path=...&ref=...`; `Cache-Control: no-store`). После Git I/O без удержания write-транзакции повторно сверяет существование сессии и неизменность привязок `(bindingId, canonicalPath)` проверяемых проектов |
| Чтение файла | `GET /api/nodes/{nodeId}/sessions/{id}/file?path=...&ref=...` | Чтение через `os.OpenRoot` строго в пределах `sessionDir` и `session_projects` (плюс опциональное чтение исторической версии по Git `ref`, включая удалённые файлы) с изоляцией закрытого каталога секретов (`Cache-Control: no-store`). Перед выдачей содержимого повторно сверяет существование сессии и конкретный авторизовавший корень (`sessionDir` или привязку проекта `(bindingId, canonicalPath)`) |
| Закрытые файлы сессии | `GET /api/nodes/{nodeId}/sessions/{id}/secrets`, `CommandIntake` (`create_secret_file`, `update_secret_file`, `delete_secret_file`) | Метаданные активных закрытых файлов `0600` этой сессии (без байтов и путей на диске) и управление их сроком хранения и удалением |
| Загрузка вложения | `POST /api/nodes/{nodeId}/sessions/{id}/uploads`, `GET\|PUT .../uploads/{attachmentId}` | Сохранение в `<sessionDir>/uploads/` через старый `POST` без клиентского UUID либо идемпотентный `PUT` по клиентскому UUID со сверкой через `GET` |
| Realtime стрим | `GET /api/ws` | Один мультиплексированный WS (`shell` + `session`) |
| Peer туннель | `GET /api/peer/connect` | Исходящий WSS от удалённой ноды к Hub (авторизация peer-ключом) |

HTTP принимает до 32 МиБ сырого JSON в адресном POST, `POST .../input`, `POST .../steer`, `PATCH .../queue/{msgId}` и `PATCH .../queue/{msgId}/versions/{version}`. Превышение возвращает `413` с JSON-кодом `payload_too_large` до передачи команды движку или удалённой ноде. Бюджет кадра Codex и лимиты multipart-загрузки проверяются отдельно.

**Различение ошибок на границе Hub → Peer (критично для идемпотентности):**
- **`503 node_offline`:** Hub отказал **до** пересылки команды в туннель (операция гарантированно не отправлена).
- **`502 peer_outcome_uncertain`:** Hub **уже отправил** команду в туннель, но связь оборвалась до получения ответа от ноды. Клиент обязан трактовать исход как неопределённый и повторять запрос с тем же `Idempotency-Key` после возврата ноды (а не генерировать новый UUID).

**Единая квитанция владельца**

- Обновлённый браузер использует `supportsCommandIntake`, а Hub пересылает команду и GET отдельными методами туннеля. Старый Hub не узнаёт путь, новый Hub отклоняет отправку владельцу без поддержки до её выполнения. Старые сессионные маршруты остаются доступными с прежними проверками. Браузер явно сообщает о прежнем режиме и использует его только для операций с подходящими возможностями узла.
- `command_intake` хранит адрес владельца, вид, отпечаток и ссылки на результат. Запись локального изменения и квитанции происходит в одной транзакции. Она переживает удаление цели. Для запуска или записи в CLI результат опирается на текущую или последнюю доказанную попытку, а для постановки в очередь окончательное подтверждение добавления и последующая доставка передаются отдельно. Stop отзывает допуск сразу и ставит паузу. Принятый повтор его не отзывает снова.
- Работа после приёма принадлежит владельцу. При перезапуске доказанно незаписанный прямой ввод и захваченная адресная строка очереди продолжаются в той же попытке, если поколение, цель и допуск ещё действуют. После первой возможной записи без подтверждения сохраняется неопределённость. Для загруженных файлов владелец завершает прерванную публикацию только из собственной подтверждённой подготовки. При запуске удаляются временные каталоги этого формата без принятой незавершённой загрузки.
- При восстановлении копии гарантии относятся к фактам, попавшим в эту копию. Смена эпохи оставляет квитанции по старому адресу и держит прежний FIFO на паузе до явно принятого снятия паузы в новой эпохе. Возвращение к более раннему снимку с прежней эпохой может потерять более поздние факты. Для административных команд полный снимок включает файлы конфигурации подключений и `<db>.intake-key`; ключ хранится у владельца с ограниченными правами и нужен для проверки прежних отпечатков.
- Выдача приглашения, его отзыв и управление конкретным входящим или исходящим подключением адресуются на локальном владельце. Секрет приглашения возвращается только исходным POST. Сверка возвращает ID приглашения, пригодный для отзыва. Удалённый `join` атомарно расходует приглашение, а файл исходящих подключений закрепляет факт локального сохранения. При неопределённой передаче на удалённый узел владелец не погашает приглашение повторно. Местное отключение и отзыв удалённого доступа остаются отдельными явными действиями.
- Динамические HTTP-ответы под `/api`, включая `/workspace`, `/diff`, `/file` и ошибки, имеют `Cache-Control: no-store`. Ранее сохранённые ответы и другие записи браузера этим заголовком не очищаются.

**Закрытые файлы сессии (`0600`) и границы изоляции**
- Владелец хранит байты закрытого файла один раз в выделенном каталоге с правами `0700` вне каталогов проектов и обычных загрузок; каждый файл создаётся атомарно (`O_CREATE|O_EXCL`) с правами `0600` и непрозрачным уникальным именем. Для отпечатка команды `create_secret_file` в `command_intake` используется ключевой HMAC (`<db>.intake-key`), чтобы не сохранять открытый хеш низкоэнтропийных значений.
- Срок действия по умолчанию — 24 часа с момента сохранения либо явный режим `keepUntilDeleted`. Повторное обращение срок не продлевает; архивирование сессии сохраняет текущий срок; явное удаление и удаление сессии немедленно прекращают доступ и удаляют файл с диска; просроченные и осиротевшие файлы очищаются при запуске узла и лениво при обращении.
- При фактической доставке ввода (включая очередь и восстановление) владелец проверяет `secretId` по принадлежности к сессии, сроку действия и сохранности прав `0600`, передаёт доверенному локальному процессу исполнителя только путь к файлу и не подменяет недоступный ID другим одноимённым файлом. Байты секрета не попадают в API, WebSocket, квитанции, журналы и хранилища браузера. Штатные `/file`, `/workspace` и `/diff` исключают и блокируют доступ к защищённому каталогу секретов, в том числе через подключённый родительский каталог, обход `git status`/`git diff` и симлинки.
- Честные пределы защиты: локальным процессам исполнителя оператор доверяет — получив путь, такой процесс может прочитать, скопировать или вывести значение; Завод не ограничивает произвольное локальное выполнение и нативную историю CLI, а удаление имени файла не отзывает уже открытый файловый дескриптор, локальные копии или ранее опубликованные данные. Название файла является открытыми метаданными.

**Границы плана, дочерних запусков, метрик `Usage`/контекста, файлов, поиска и настроек**
- Структурированный план (`plan` с `entries`), статусы/результаты дочерних запусков и метрики `TokenUsage` (`inputTokens`, `outputTokens`, опциональные `cacheReadTokens`, `cacheWriteTokens`, `totalTokens`, `costUsd`, `costEstimated`, `contextUsed`, `contextLimit`, `usageScope`: `request`/`turn`/`session`) отображаются строго по фактически зафиксированным событиям. Подтверждённый `0` отличается от отсутствующего (неизвестного) поля; если харнес не прислал точную `costUsd`, клиент рассчитывает ориентировочную стоимость (`~`) по справочнику тарифов моделей (с учётом cache read/write) и явно помечает неполноту (`costPartial`), когда часть ходов относится к неизвестной модели или без токенов.
- Перед выдачей ответов `/file`, `/diff` и `/workspace` движок повторно проверяет в SQLite (без удержания транзакции записи на время I/O), что сессия не удалена и авторизовавшие корни (`sessionDir` и/или привязки проектов `(bindingId, canonicalPath)`) по-прежнему принадлежат сессии; при отзыве или перепривязке возвращаются `403`/`404` (для `/workspace` отозванные проекты исключаются из выдачи). `git diff` ограничен 50 файлами на страницу (максимум 200), 2 МиБ на diff и 256 КиБ на патч (чтение файла — 2 МиБ) и поддерживает режимы `working`, `commits` (`base..HEAD`), `branch` и одиночный `commit`, а также дозагрузку контекста ханков и просмотр версий по `ref`.
- Общий поиск (`⌘K`) объединяет мгновенную фильтрацию локальных метаданных с серверным SQLite FTS5-индексом всех сессий и сообщений на всех онлайн-узлах с `supportsServerSearch` (включая архивные, с исключением закрытых дочерних потоков и секрет-маркеров) и переходом к найденной фразе. Настройки узла (`GET|PUT /api/nodes/{nodeId}/settings`) хранятся версионно в SQLite с проверкой `expectedVersion` (синхронизируются между браузерами поверх локального кэша `localStorage`) и отделены от сессионных параметров `PATCH` (`modelId`, `thinkingLevel`, `permissionMode`); правила `allow`/`deny` разрешений по средам применяются движком при поступлении диалогов разрешений (`deny` всегда имеет приоритет над `allow`).
- Новый `zavod auth link` выпускает одноразовую ссылку `#/auth/redeem?id=<sessionId>&code=<code>` со сроком действия 5 минут по серверному времени. До погашения запись хранится в `auth_sessions` с префиксом `pending:` в `token_hash` и целым сроком `exchange_expires_at_ns`, поэтому секрет обмена отвергается обычными HTTP-маршрутами, `/api/ws` и прежним `GET`/`POST /api/auth/redeem`.
- Погашение выполняется только через `POST /api/auth/exchange` (ограниченное тело JSON `{"id","code"}`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`). Атомарная транзакция SQLite проверяет срок по серверному времени уже после захвата писателя и заменяет `pending:`-хеш новым независимым 256-битным секретом `HttpOnly`-cookie; после погашения исходный `code` не даёт доступа и не погашается повторно. Ошибки несоответствия, истечения, отзыва и повтора возвращают единый `401` без оракула существования по `id`.
- Каждая машина хранит свои браузерные сессии. В настройках выбирают машину, чей адрес должен открыть телефон. `GET /api/auth/devices/{nodeId}` возвращает её адрес HTTPS и список действующих сессий и ожидающих ссылок без секретов. `POST` с полем `label` выпускает ссылку на заданный администратором `--public-url`. Без этого параметра выпуск QR-кода недоступен. Браузер строит QR-код локально. До первого погашения любой обладатель кода может войти.
- Управление устройствами требует авторизации оператора и заголовка `X-Zavod-Devices: 1`. При наличии `Origin` он должен совпадать с адресом запроса. Для другой машины используется прямое двустороннее соединение и вызов `auth.devices` без пересылки дальше. Доверяйте только своим узлам. Обе стороны соединения могут выпускать и отзывать ссылки и сессии друг друга. Отзыв соединения с машиной не отзывает уже выданные браузерные сессии.
- `DELETE /api/auth/devices/{nodeId}/{id}` отзывает и ожидающую ссылку, и действующую сессию. Сервер закрывает все её соединения `/api/ws` с кодом 4001. `zavod auth revoke <sessionId>` сначала фиксирует отзыв в SQLite, затем уведомляет работающий локальный сервер. Если уведомить его не получилось, CLI сообщает об этом, а уже открытые соединения могут сохраниться до повторного отзыва или перезапуска. Доступ машин через `/api/peer/connect` независим от браузерных сессий.
- Браузер очищает фрагмент адреса через `history.replaceState` до отправки `POST /api/auth/exchange`, однако исходная навигация (включая фрагмент `#/auth/redeem?...`) могла попасть в историю браузера (например, Chromium) до запуска скрипта. Переход по auth-фрагменту (`#/auth/redeem?...` новой или старой формы) из уже открытого документа перехватывается по `hashchange` до штатного `App` (а `SessionNavigationController` не переписывает auth-фрагмент на `popstate`/`hashchange` и при синхронизации): прежний интерфейс немедленно скрывается и размонтируется, поздний ответ прерванного стартового обмена игнорируется, а документ перезагружается на единый загрузочный путь `confirmOperatorLink` (разрывая старый `/api/ws`, отменяя ожидающий `fetch` и оставляя несохранённый черновик в прежнем документе). Явный HTTP-отказ сервера (`4xx`/`5xx`) не превращается в успех через `/api/auth/status` (при этом временный `5xx` отличается от финального `401` и старого `404`). После ответа `200`, потери тела или сетевой неопределённости вход подтверждается только при совпадении `authenticated === true` и `cookieSessionId === id` в ответе `/api/auth/status`, поэтому отклонённый браузером `Set-Cookie`, режимы `loopback`, `trusted_lan`, валидный `Bearer` без cookie и прежняя cookie другого ID подтверждением не считаются.
- Существующие живые сессии и старые повторяемые ссылки (`#/auth/redeem?token=...`, `GET`/`POST /api/auth/redeem`) сохраняют прежний контракт до отзыва; `GET /api/auth/redeem?token=...` передаёт сам токен в HTTP URL запроса. Для старой фрагментной ссылки без ожидаемого `id` браузер не подтверждает вход по общему `/api/auth/status`.

**Совместимость условного архивирования со старыми узлами:**
- Через peer-туннель `guardedArchive` идёт отдельным RPC-методом `guarded_archive` без поля `archived`. Старый `PATCH` мог проигнорировать незнакомое условие и вернуть ложный `200`, поэтому отдельный метод нужен для явного отказа старого владельца с кодом `400`. Hub также проверяет `archiveRevision >= 1` и ожидаемое значение `archivedAt` в ответе; при несоответствии возвращает `409`.
- Старый узел не соблюдает новые запреты архива. Обновлённый интерфейс отключает скрытие на узлах без `SessionSummary.archive`, допускает восстановление только после явного подтверждения через `archived: false` без проверки версии и удерживает в основном списке архивные задачи старого узла с активностью, ожиданием, ошибкой или неопределённостью.

**Восстановление первой отправки и старые узлы**
- Поддержку `known-projects`, `creation-receipts`, `input-receipts` и `GET|PUT .../uploads/{attachmentId}` показывает флаг `NodeInfo.supportsFirstSendRecovery`. Если флага нет или он равен `false`, новый сервер (Hub) отвечает `400` на проксируемые запросы к такому узлу. Сам старый сервер без этих маршрутов возвращать `400` не обязан.
- Список `known-projects` берётся только из сохранённых записей узла без обхода диска и включает обычные каталоги без Git.
- Квитанции создания и прямого ввода подтверждают лишь запись команды на сервере, а доставку исполнителю отражает `deliveryState`. Проверка вложения, в отличие от них, подтверждает готовность самого файла.
- Сервер хранит для вложения закрытую копию в приватном реестре и открытую в `<sessionDir>/uploads/`. Для обычных файлов при `GET`, повторе `PUT` и перед передачей исполнителю открытый файл сверяется с закрытой копией, причём после проверки файл по переданному пути может измениться до чтения исполнителем. Для изображений открытая копия не сверяется, потому что `GET` и повтор `PUT` опираются на приватный реестр, а исполнителю передаются закрытые байты.
- При подмене, повреждении или конфликте файла сервер отказывает без автоматической перезаписи и возвращает `403` или `409` по HTTP либо `not_sent` с причиной `attachment_verification_failed` при доставке. При неполной записи или потере ответа молчаливого повтора тоже нет, поэтому ситуацию разбирают вручную через сверку, удаление или замену вложения либо сброс попытки с подтверждением.
- Загрузки через старый `POST .../uploads` не принимают клиентский `attachmentId` и не дедуплицируются. Если ответ потерян при обрыве или узел старый, клиент не знает идентификатор и не может сверить загрузку через `GET .../uploads/{attachmentId}`, поэтому её статус остаётся неопределённым без автоматического повтора.
- Для `409` клиент учитывает причину `details.reason` только при одновременном статусе `409` и коде `conflict`. При первой попытке ввода `session_busy` переводит ввод в отклонённое состояние с сохранением сессии и редактируемого черновика. После уже возникшей неопределённости любой `409` сохраняет ключ и неопределённый статус. Старый посредник может вернуть `409` без поля `details.reason`, поэтому клиент трактует такой ответ как непрозрачный конфликт, сохраняет локальный текст и запрещает считать его подтверждённым приёмом или отказом.
- Квитанции `creation-receipts` и `input-receipts` подтверждают существование записи по `commandId` на узле без проверки совпадения тела запроса. После любого наблюдаемого `409` при создании сессии клиент блокирует привязку по квитанции в памяти и после перезагрузки, чтобы исключить отправку файлов и текста в чужую сессию. При подтверждённом `idempotency_key_conflict` повтор с тем же ключом также заблокирован, при непрозрачном `409` в памяти остаётся доступен идентичный повтор `POST .../sessions` с прежним ключом и телом. При подтверждённом `idempotency_key_conflict` или непрозрачном `409` на вводе сверка квитанции сохраняет локальный текст черновика.

**Адресная доставка, Stop, перезапуск и защищённое возобновление очереди**
- Поддержку `POST .../steer` и версионных `PATCH|DELETE .../queue/{msgId}/versions/{version}` объявляет флаг `NodeInfo.supportsGuardedDelivery`, а поддержку `POST .../queue/resume-guarded` — флаг `NodeInfo.supportsGuardedResume`. Если флаг отсутствует или равен `false`, Hub отклоняет проксируемый вызов с `400`, а новый клиент отключает соответствующую операцию без тихого отката на прежние маршруты без проверки версии, ожидаемого хода или курсора.
- В модели доставки различаются намерение (`Idempotency-Key`, `commandId`, `intakeCommandId`), запись в канал (`written`, `written_to_stdin`), явное подтверждение протокола (`acknowledged`), прежнее обобщённое состояние квитанции (`delivered`), отказ до записи (`not_sent`), отказ исполнителя после записи (`rejected`), ошибка (`failed`), наблюдаемая регистрация в ходе (`registered`), остаток во внутренней очереди (`left_pending`) и неопределённость (`uncertain`). Запись `written_to_stdin` и прежнее `delivered` не равны явному `acknowledged`, не доказывают применения и не отменяют более поздний отрицательный факт. При смешанных версиях историческую попытку связывают только по сохранённым адресам (`deliveryAttemptId`, `turnId`, `streamId`, `commandId`).
- Явное предложение перезапуска процесса после отказа отправки, уточнения или возобновления очереди опирается только на ответ `409` с `code: conflict` и `details.reason=restart_required`. Старые узлы могут не передавать `details.reason`. Историческое событие само по себе не доказывает текущей блокировки живого процесса.
- Повтор изменяющего запроса с исходным `Idempotency-Key` и телом отличается от безопасной проверки чтения. Если владелец ещё не получил исходный запрос, повтор может впервые донести операцию до него без гарантии успеха. Безопасное чтение `GET .../input-receipts/{commandId}` применимо только к прямому вводу (`send`, `steer` и атомарному переносу из очереди). Для постановки в очередь (`queue`) этот маршрут неприменим. В самой очереди хранится `intakeCommandId`, и часть событий `queue` передаёт его внутри вложенного объекта `message`, тогда как на пользовательском `MessageEventPayload` при обычном извлечении из очереди это значение записано в `commandId` вместе со ссылкой `queueMessageId`. Атомарный перенос из очереди выполняется отдельной командой со своим `commandId` и ссылкой `queueMessageId`. Клиент сверяет постановку в очередь через переподписку по доступным `intakeCommandId` и `commandId` без расчёта на обязательное наличие `intakeCommandId` в истории.
- `POST .../stop` и `POST .../restart` относятся к текущему процессу сессии в момент получения владельцем. Задержанный `Stop` способен прервать уже следующий ход этой же сессии, поставить очередь на паузу и отменить открытые запросы. Задержанный `restart` способен перезапустить другой текущий процесс. Автоматический повтор `Stop` или `restart` после неопределённости запрещён.
- Версионные `PATCH|DELETE .../queue/{msgId}/versions/{version}` не используют `Idempotency-Key` и защищаются проверкой `version` на владельце; правила локального восстановления, блокировок и сверки описаны в [design/delivery.md](design/delivery.md).
- Для `POST .../queue/resume-guarded` движок сначала проверяет `NeedsRestart()` живого процесса под `commitPublishMu` до обращения к хранилищу. Затем хранилище в одной транзакции SQLite проверяет совпадение `nodeEpoch`, диапазон `1 <= seq <= last_seq`, активную паузу `queue_paused == 1`, отсутствие более новых событий `session` или `queue` этой сессии после `seq` и снимает паузу. Повторный `Stop` на паузе создаёт событие `session` и делает старый запрос возобновления непригодным, в том числе после перезапуска. После смены статуса сессии или состава очереди может понадобиться новое нажатие. Старый маршрут `POST .../queue/resume` остаётся для прежних клиентов без привязки к курсору, тоже проверяет `NeedsRestart()` на движке, но не защищён от снятия более новой паузы. Новый UI к нему не откатывается.

**Границы решений разрешений, параметров запуска и смешанных версий**
- В исчерпывающей схеме разрешений (`x-zavod-permission` с `anyOf`/`const`) владелец проверяет ответ до захвата `pending → answering`. Ключи JSON-объектов допускают перестановку, тогда как порядок элементов массива, пробелы строк и точный числовой токен должны совпасть буквально. Неверный ответ отклоняется с `400` без записи и оставляет диалог открытым для исправления. Старое исключение составного отказа (`denied.rejection`) к новой схеме не относится.
- Для составных решений с числами Hub передаёт исходный JSON подтверждённых вариантов в `Dialog.permissionDecisionExactJson`, а точный записанный ответ в `Dialog.answerExactJson`. Это позволяет различить `1` и `1.0`, а также соседние целые за пределами безопасного диапазона IEEE-754. Браузер показывает точное значение при выборе и подтверждении, включает его в отпечаток предложения и отправляет через `answerJson`. Владелец повторно проверяет совпадение токена по сохранённым данным. Без подтверждённого точного значения числовой вариант пропускается, а если браузер не может представить данные формы конечным JSON, блокируется отправка из этой формы. История сопоставляет числовой ответ по точному значению.
- Прежний клиент отправляет объект `answer`. Обновлённый HTTP-вход сохраняет числовые токены обеих форм в `RespondDialogCmd.AnswerJSON` и передаёт их по прежнему маршруту peer RPC. При объектном ответе обновлённый владелец дополнительно проверяет, не сливаются ли несколько предложенных значений при преобразовании чисел в binary64. При коллизии он возвращает `400` до захвата запроса. Старый Hub передаёт объектный ответ без признака точного выбора, поэтому эта проверка действует и через него. Однозначные прежние ответы по-прежнему принимаются.
- Для нового отображения разрешений и обязательного отдельного просмотра нужен обновлённый браузерный интерфейс Hub, а для серверного отклонения ошибочного решения до захвата нужен обновлённый владелец. Смешанные роли сохраняют старый формат и его ограничения. Новые гарантии не переносятся между старым и новым узлом.
- Параметры выполнения (`RuntimeSettings` с `launch`, `sent`, `observed` и `scope`) различают сохранённые настройки сессии, параметры запуска процесса, реально отправленное по проводу и наблюдаемые значения в пределах источника. Снимок запуска не меняется при правке параметров через `PATCH`. Сохранённый выбор сообщения фиксируется в транзакции фактического приёма (для очереди в момент извлечения или переноса). Уточнение относится к текущему ходу и не создаёт нового запуска. На любом отказе новые поля присутствуют только если соответствующие данные исполнителя уже были зафиксированы.
- На смешанной паре старый Hub отбрасывает новые поля параметров при пересылке снимка, тогда как у нового владельца они сохраняются. Старый владелец их не создаёт. Подробности по протоколам Codex, ACP и Pi зафиксированы в [specs/03-driver-transport.md](specs/03-driver-transport.md).

---

## 3. Межмодульные Go-порты (`internal/domain`)

### 3.1. Порт хранилища сессий (`domain.Store` → реализует `internal/store`)

```go
type Store interface {
    NodeMeta(ctx context.Context) (NodeMeta, error)

    // Сессии, снимки и запуск
    CreateSession(ctx context.Context, cmd CreateSessionCmd) (CreateSessionResult, error)
    GetSession(ctx context.Context, sessionID string) (Session, error)
    ListShellSnapshot(ctx context.Context) (ShellSnapshot, error) // 1 read-tx: items + maxSeq + nodeEpoch
    PatchSession(ctx context.Context, cmd PatchSessionCmd) (Session, StreamEvent, error)
    DeleteSession(ctx context.Context, sessionID string) (DeleteResult, error) // 1 tx, ON DELETE CASCADE

    // launchAttemptId + runtime_leases (защита Resume vs Stop/Delete и аварии между spawn и native open)
    ReserveLaunch(ctx context.Context, sessionID string) (LaunchReservation, error)
    RecordRuntimeLease(ctx context.Context, res LaunchReservation, lease RuntimeLease) (stillValid bool, err error)
    ClearRuntimeLease(ctx context.Context, sessionID string, launchID int64) error
    ListStaleLeases(ctx context.Context) ([]RuntimeLease, error)

    // Двухфазная доставка + квитанции
    LookupReceipt(ctx context.Context, commandID, op, targetID, bodyHash string) (*CommandReceipt, error)
    BeginDirectInput(ctx context.Context, req BeginDirectInputReq) (DirectInputLease, error) // 1 tx: receipt lookup/insert + attempt(dispatching) + event
    FinishDelivery(ctx context.Context, attemptID string, state DeliveryState, errCode string) ([]StreamEvent, error)
    MarkInflightUncertain(ctx context.Context) (int64, error)

    // Очередь (атомарное взятие конкретной версии + проверка паузы в 1 tx)
    EnqueueMessage(ctx context.Context, cmd EnqueueCmd) (QueuedMessage, *CommandReceipt, *StreamEvent, error)
    UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (QueuedMessage, StreamEvent, error)
    UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (QueuedMessage, StreamEvent, error)
    DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) (StreamEvent, error)
    DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) (StreamEvent, error)
    SetQueuePaused(ctx context.Context, sessionID string, paused bool) (StreamEvent, error)
    ResumeQueueGuarded(ctx context.Context, cmd ResumeQueueGuardedCmd) (StreamEvent, error)
    ClaimNextQueuedForDispatch(ctx context.Context, sessionID string) (*QueuedDispatchLease, error) // 1 tx: check !paused + lock(id,version,text) + attempt(dispatching)

    // Диалоги (1 tx: вернуть квитанцию ИЛИ вставить квитанцию + попытку + pending -> answering)
    OpenDialog(ctx context.Context, d Dialog) (StreamEvent, error)
    BeginDialogAnswer(ctx context.Context, req BeginDialogAnswerReq) (DialogAnswerLease, error)
    FinishDialogAnswer(ctx context.Context, requestID, attemptID string, state DialogState, errCode string) (StreamEvent, error)
    CancelDialog(ctx context.Context, requestID string) (StreamEvent, error)

    // Стримы и события (X-Ray дерево: root + subagent)
    UpsertStream(ctx context.Context, s Stream) error
    AppendEvents(ctx context.Context, sessionID string, events []NewStreamEvent) ([]StreamEvent, error)
    ReadSessionSnapshot(ctx context.Context, sessionID string) (SessionSnapshot, error) // 1 read-tx: session+streams+events+queue+dialogs+projects+seq
    ReadEventsAfter(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]StreamEvent, bool, error)

    // Проекты (единственный источник прав; все мутации пишут событие и двигают seq)
    AttachProject(ctx context.Context, sessionID string, p ProjectRef) (ProjectRef, StreamEvent, error)
    DetachProject(ctx context.Context, sessionID, projectName string) (StreamEvent, error)
    ListProjects(ctx context.Context, sessionID string) ([]ProjectRef, error)
}
```

### 3.2. Порт пиров и авторизации (`domain.AuthPeerStore` → реализует `internal/store`, вызывает `internal/transport`)

```go
type AuthPeerStore interface {
    CreatePeerInvite(ctx context.Context, name, tokenHash string, expiresAt time.Time) (PeerInvite, error)
    ConsumePeerInvite(ctx context.Context, tokenHash string, peer Peer) (Peer, error) // 1 tx
    VerifyPeerCredential(ctx context.Context, credentialHash string) (*Peer, error)
    TouchPeer(ctx context.Context, peerID string, at time.Time) error
    ListPeers(ctx context.Context) ([]Peer, error)
    RevokePeer(ctx context.Context, peerID string) error

    CreateAuthSession(ctx context.Context, label, tokenHash string) (AuthSession, error)
    CreateAuthLink(ctx context.Context, label, pendingHash string, ttl time.Duration) (AuthSession, error)
    RedeemAuthLink(ctx context.Context, sessionID, pendingHash, newTokenHash string) (*AuthSession, error)
    TouchAuthSession(ctx context.Context, tokenHash string, at time.Time) (*AuthSession, error)
    ListAuthSessions(ctx context.Context) ([]AuthSession, error)
    AuthSessionActive(ctx context.Context, sessionID string) (bool, error)
    RevokeAuthSession(ctx context.Context, sessionID string) error
}
```

### 3.3. Порт движка и подписок (`domain.EngineService` → реализует `internal/engine`, вызывает `internal/transport`)

```go
type ShellSubscription interface {
    Snapshot() ShellSnapshot
    Events() <-chan ShellDelta
    NeedsResync() bool
    Close()
}

type SessionSubscription interface {
    Initial() SessionSyncInit // либо Snapshot, либо Events после afterSeq, либо ResyncRequired
    Events() <-chan StreamEvent
    Resync() <-chan ResyncReason
    Close()
}

type EngineService interface {
    NodeInfo(ctx context.Context) (NodeInfo, error)
    CreateSession(ctx context.Context, cmd CreateSessionCmd) (CreateSessionResult, error)
    PatchSession(ctx context.Context, cmd PatchSessionCmd) (Session, error)
    DeleteSession(ctx context.Context, sessionID string) error
    SubmitInput(ctx context.Context, cmd SubmitInputCmd) (SubmitInputResult, error)
    SteerSession(ctx context.Context, cmd SteerSessionCmd) (SubmitInputResult, error)
    UpdateQueuedMessage(ctx context.Context, sessionID, msgID, text string) (QueuedMessage, error)
    UpdateQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64, text string) (QueuedMessage, error)
    DeleteQueuedMessage(ctx context.Context, sessionID, msgID string) error
    DeleteQueuedMessageVersion(ctx context.Context, sessionID, msgID string, expectedVersion int64) error
    ResumeQueue(ctx context.Context, sessionID string) error
    ResumeQueueGuarded(ctx context.Context, cmd ResumeQueueGuardedCmd) error
    StopSession(ctx context.Context, sessionID string) error
    RestartSession(ctx context.Context, sessionID string) error
    RespondDialog(ctx context.Context, cmd RespondDialogCmd) (RespondDialogResult, error)
    AttachProject(ctx context.Context, sessionID, rawPath string) (ProjectRef, error)
    DetachProject(ctx context.Context, sessionID, projectName string) error
    InspectWorkspace(ctx context.Context, sessionID string) (WorkspaceView, error)
    LocalDiff(ctx context.Context, sessionID string, opts DiffOpts) (WorkspaceDiff, error)
    ReadFile(ctx context.Context, sessionID, reqPath string) (FileContent, error)

    SubscribeShell(ctx context.Context) (ShellSubscription, error)
    SubscribeSession(ctx context.Context, sessionID string, afterEpoch string, afterSeq int64) (SessionSubscription, error)
}
```

### 3.4. Порт харнеса (`domain.HarnessDriver` → реализует `internal/driver`)

Ключевые усиления против F1.1, F1.2 и F3:
- `onSpawned func(lease RuntimeLease) error` вызывается **сразу после `exec.Cmd.Start()` и ДО открытия нативной сессии в CLI** — если `RecordRuntimeLease` вернул `stillValid == false`, драйвер немедленно убивает процесс и возвращает `ErrLaunchSuperseded`.
- `beforeWrite func() error` передаётся в `SendInput` / `Steer` / `RespondDialog` и вызывается **под тем же write-локом, что и запись в stdin** — если `Stop` уже отозвал поколение или поставил очередь на паузу, запись отменяется с `DeliveryOutcome{State: NotSent}` до отправки первого байта.
- В пилоте изменение корней песочницы **всегда** применяется при перезапуске процесса (никаких спекулятивных флагов `SandboxHotExpand`/`SandboxHotRevoke` без метода).

```go
type Capabilities struct {
    Harness              string
    SupportsSteer        bool
    SupportsThinking     bool
    SupportsNativeResume bool
    SupportsSubagents    bool
    DialogAnswerMode     DialogAckMode // "written_to_stdin" | "protocol_acked"
    Models               []ModelInfo
    PermissionModes      []string
    PermissionModeKinds  map[string]PermissionModeKind
}

type DeliveryGuard struct {
    LaunchAttemptID   int64
    DeliveryAttemptID string
    BeforeWrite       func() error               // предварительная проверка под write-локом stdin
    WithWriteAttempt  func(write func()) error   // удержание права записи на время неблокирующей попытки
    OnWriteStart      func()                     // фиксация первого принятого stdin байта под той же защитой
    OnWriteComplete   func()                     // фиксация полного завершения записи кадра
}

type DriverSession interface {
    PID() int
    PGID() int
    NativeSessionID() string
    SendInput(ctx context.Context, input TurnInput, guard DeliveryGuard) DeliveryOutcome
    Steer(ctx context.Context, input TurnInput, guard DeliveryGuard) DeliveryOutcome
    RespondDialog(ctx context.Context, requestID string, answer []byte, guard DeliveryGuard) DeliveryOutcome
    StopTurn(ctx context.Context) error // не блокируется на SendInput
    Close(ctx context.Context) error    // SIGTERM -> grace -> SIGKILL по PGID, идемпотентна
}

type HarnessDriver interface {
    Name() string
    Capabilities(ctx context.Context) (Capabilities, error)
    // onSpawned вызывается после exec.Cmd.Start() ДО открытия нативной сессии CLI.
    Start(ctx context.Context, spec LaunchSpec, onSpawned func(RuntimeLease) error, sink DriverEventSink) (DriverSession, error)
}
```

### 3.5. Порт воркспейса (`domain.WorkspaceInspector` → реализует `internal/workspace`)

```go
type WorkspaceInspector interface {
    EnsureSessionDir(sessionID string) (string, error)
    SyncAgentManifest(sessionDir string, projects []ProjectRef) error // строго ONE-WAY
    CanonicalizeProject(rawPath string) (ProjectRef, error)
    InspectWorkspace(ctx context.Context, projects []ProjectRef) (WorkspaceView, error)
    LocalDiff(ctx context.Context, projects []ProjectRef, opts DiffOpts) (WorkspaceDiff, error)
    ReadAuthorizedFile(ctx context.Context, sessionDir string, projects []ProjectRef, reqPath string) (FileContent, error) // через os.OpenRoot (Go 1.24+)
}
```

---

## 4. Контракт WebSocket-фреймов и восстановление открытой ленты

- **Любая видимая мутация сессии** (событие харнеса, переименование, правка/пауза очереди, ответ на диалог, `attach`/`detach` проекта) пишет событие в `stream_events` в той же SQLite-транзакции и публикуется в брокер **строго после коммита**. Поэтому `session.seq` растёт монотонно на любое видимое изменение. `FinishDelivery` возвращает все записанные в транзакции события по порядку `seq` без перескока промежуточного номера при ошибке дочитывания. После коммита полная сводка `shell` для последней версии читается с отдельным ограничением 40 мс без зависимости от живости HTTP-запроса, если есть активные или активируемые подписки `shell`. При ошибке чтения сводки или потере подписки требуется свежий `shell.snapshot`. В обеих ролях (локальный WebSocket и peer-туннель) соединение при возможности остаётся открытым, а при ошибке самой замены закрывается для переподключения. При явной отмене подписки или закрытии клиента цикл завершается без принудительного обрыва. Уже записанное восстанавливается из истории и снимков. Эта схема не обещает непрерывной доставки и однократного исполнения внешних действий. Для описанных гарантий нужен обновлённый владелец. С прежним владельцем ошибка повторного снимка могла оставить подключённый список без обновлений, а удаление сессии с потерей обновления списка могло вернуть HTTP `502` уже после фиксации.
- **Возврат удалённой ноды при открытом браузерном WS:** когда peer-туннель `work-mac` переподключается к Hub, Hub:
  1. обновляет `shell` браузерам свежим `shell.snapshot(nodeId, nodeEpoch, seq, items)` и `node.status(online)`;
  2. для подписки с поддержкой страниц отправляет `session.resync_required(reason="node_reconnected")`. Браузер создаёт новый `subId` на том же WebSocket и передаёт последний принятый курсор. Для старого браузера или пира Hub запрашивает свежий `session.snapshot` на прежнем `subId`.

Первая страница несёт метаданные сессии, следующие передают потоки, очередь, диалоги, проекты и журнал из одного среза SQLite. При совпадении эпохи журнал начинается после `afterSeq`, а состояние очереди и остальные коллекции берутся целиком на момент среза. Если курсор отсутствует или устарел, журнал начинается с начала. Браузер заменяет состояние, дополняет журнал и продвигает курсор после терминальной страницы. События после среза поступают от брокера обычным `session.events`.

Нода начинает следующую страницу после подтверждения предыдущей. Hub подтверждает кадр пиру после подтверждения браузером, сохраняя у себя только отдельные страницы. Нода сохраняет исходное состояние до отправки и закрывает транзакцию чтения. Страницы журнала до зафиксированной границы читаются отдельно. Подключения из выделенного пула SQLite освобождаются до ожидания подтверждения. Для временных файлов исходного состояния действует общий лимит в 1 ГиБ на хранилище ноды. Буферы освобождаются при отмене подписки, обрыве связи или тайм-ауте ожидания. Возможность `historyPages` согласуется в `hello` и `hello.ack` пир-туннеля, браузер запрашивает её в `subscribe.session`. Ограничение монолитного снимка сохраняется на старом пути.

При поэтапном обновлении сначала обновите Hub. Если старая нода не передаёт `not_found` при удалении, Hub подтверждает удаление по `shell.delta.removedIds` в её пир-туннеле и отправляет адресный `session.subscription_error` с кодом `not_found` всем затронутым подпискам.

| Направление | Тип фрейма | Поля | Правило курсора |
|---|---|---|---|
| C → S | `subscribe.shell` | `cursors: map[nodeId]{nodeEpoch, seq}` | Независим от `session` |
| C → S | `subscribe.session` | `subId, nodeId, sessionId, afterEpoch?, afterSeq?, historyPages?` | Независим от `shell` |
| C → S | `unsubscribe.session` | `subId` | Прекращает доставку для `subId` |
| S → C | `shell.snapshot` | `nodeId, nodeEpoch, seq, items[]` | Заменяет только срез `nodeId`, сбрасывает `shellCursor[nodeId]` |
| S → C | `shell.delta` | `nodeId, nodeEpoch, seq, upserts[], removedIds[]` | Только если `epoch == shellCursor[nodeId].epoch && seq > shellCursor[nodeId].seq` |
| S → C | `node.status` | `nodeId, state (online\|offline), nodeEpoch?` | При `offline` блокирует запись на эту ноду |
| C → S | `session.history_ack` | `subId, index` | Разрешает передачу следующей страницы |
| S → C | `session.history` | `subId, nodeId, sessionId, nodeEpoch, index, baseSeq, seq, done` и данные страницы | Курсор продвигается при приёме всех страниц до `done` включительно |
| S → C | `session.snapshot` | `subId, nodeId, sessionId, nodeEpoch, seq, state` | Отбрасывается, если `subId != activeSubId`; ставит `sessionCursor[nodeId][sessionId]` |
| S → C | `session.events` | `subId, nodeId, sessionId, nodeEpoch, events[]` | Применяются события с `e.seq > sessionCursor[nodeId][sessionId].seq`. Пустая пачка подтверждает успешную подписку после курсора без новых событий. |
| S → C | `session.resync_required` | `subId, nodeId, sessionId, reason` | Клиент отправляет последний принятый курсор при `node_reconnected` и `backpressure`, открывает полный снимок при `epoch_changed` и `seq_gap` |
| S → C | `session.subscription_error` | `subId, nodeId, sessionId, code` | Сообщает об ошибке подписки без продвижения курсора. Удаление сессии прерывает ожидание подтверждения страницы и завершает подписку с `not_found`. При `node_offline` Hub сохраняет адрес подписки и повторно открывает её, когда нода возвращается. |

---

## 5. Границы веб-модулей (`web/src`)

`QueueStore` ведёт правку, версионное удаление, защищённое возобновление очереди и сверку с событиями сессии, обновляя журнал восстановления. Атомарный перенос из очереди в уточнение вынесен в `QueuePromoteStore`, который работает с `Idempotency-Key`, `expectedTurnId` и квитанциями.

`DialogStore` отправляет ответы на диалоги, сверяет HTTP-ответы с состоянием сервера и обновляет журнал восстановления. Интерфейс вопросов отвечает за показ активного вопроса, порядок уведомлений, прокрутку, фокус и защиту жестов.

`SessionStore` ведёт подписку WebSocket, курсоры и постраничную историю, выделяя команды `stop` и `restart` в `SessionControlOps` со сверкой по статусу сессии. `ComposerStore` владеет черновиками, загрузкой вложений, отправкой прямого ввода и сверкой восстановленных команд.

`CommandIntake` ведёт единый контур изменяющих команд и хранит в `localStorage` только непрозрачные адреса `(nodeId, nodeEpoch, commandId)` без пользовательского текста, путей и байтов файлов. Интерфейс уведомлений показывает текущие предупреждения и передаёт сверку, повтор и снятие владельцам состояния.
