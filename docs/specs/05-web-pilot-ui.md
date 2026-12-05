# Мини-спека 05: Frontend (`Vite + Svelte 5` + WS Store + Inline X-Ray + 3-Pane UI)

**Волна:** Wave 1 (параллельно с 01, 02, 03 — работает против сгенерированных типов `web/src/gen/` и мокового WS)  
**Зона владения:** `web/` *(кроме генерируемых файлов в `web/src/gen/`)*  
**Контракт:** строго `web/src/gen/` (`openapi-typescript` + `openapi-fetch`) и WS-протокол из §3 [ARCHITECTURE.md](../ARCHITECTURE.md).

## Цель

Чистый, быстрый SPA на **Vite + Svelte 5** (runes, без SvelteKit и без TanStack Query для live-стейта), воспроизводящий удачную эргономику inline X-Ray из v1 и 3-колоночную компоновку с правой панелью Workspace / Changes (Local Git Diff).

Размеры панелей, переходы между режимами и доступность описаны в [правилах адаптивного интерфейса](../design/visual.md).

## Требования

1. **Тонкие сторы на рунах Svelte 5 (`web/src/stores/`):**
   - `ws.svelte.ts` — единственный владелец WebSocket `/api/ws`, реконнект с backoff, строгий сброс устаревших обработчиков при смене соединения (никаких «призрачных» колбэков после `reconnect`).
   - `shell.svelte.ts` — понодовая карта `nodes`, `sessionsByNode`, независимый курсор `shellCursor[nodeId] = { nodeEpoch, seq }`. Кадр `shell` никогда не трогает курсор открытой сессии. После переподключения браузерного WS клиент перечитывает каталог нод, сохраняя статусы и эпохи из кадров, полученных после запуска запроса.
   - `session.svelte.ts` — открытая сессия, независимый курсор `sessionCursor[nodeId][sessionId]` + `activeSubId` (кадры старого `subId` или другой сессии отбрасываются немедленно), обработка `session.resync_required` (в т.ч. `reason="node_reconnected"` без перезагрузки страницы), адресные ошибки `session.subscription_error`, список `streams` (root + subagents), очередь, открытые диалоги, `uncertain` баннеры.
   - `composer.svelte.ts` — генерация и сохранение `intakeCommandId` (UUIDv7) до подтверждения отправки, чтобы при `502 peer_outcome_uncertain` или обрыве сети кнопка Retry всегда повторяла исходный `commandId` (и не создавала новый UUID); создание сессии удерживает исходные `nodeId`, тело и ключ для повтора при неопределённом исходе. Черновики диалогов привязаны строго к `(nodeId, sessionId, requestId)`.
2. **Композиция и UI (`web/src/components/`):**
   - Tailwind CSS v4 + Bits UI / shadcn-svelte + Lucide + TanStack Virtual (виртуализация длинных лент и списков файлов). Никакого глобального монолитного CSS.
   - **Левый сайдбар:** список нод с индикатором `online / offline` и список задач/сессий с фильтрацией и статусами (`running`, `waiting_input`, `interrupted`, `uncertain`).
   - **Центральная лента (Inline X-Ray):**
     - Ход с действиями по умолчанию свёрнут в компактную полоску (`N actions · read, bash, web`);
     - Клик раскрывает вертикальную ось: курсивный thinking, выровненные строки тулколлов (`READ`/`BASH`/`WEB`/etc., бейджи cwd, `exit 0`, строк), кнопка `more` (полный вывод), вложенная секция `Technical details` (канонический объект + raw arguments);
     - Бейдж/раскрытие субагентов через тот же рекурсивный компонент ленты (`StreamFeed.svelte`);
     - Композер с выбором харнеса/модели/thinking строго по `Capabilities` (ноль харнес-веток по именам в компонентах!), очередь сообщений с правкой/удалением и кнопкой `Stop` / `Resume queue`.
   - **Правая расширяемая панель (вкладки):**
     - `Workspace` — прикреплённые проекты, ветки, кнопки `Attach` / `Detach` (с явным предупреждением, если активный процесс сохраняет старый sandbox до перезапуска);
     - `Changes` — локальный `git diff` по прикреплённым проектам + просмотр файла по клику на чип;
     - `Subagent` — опциональный просмотр выбранного субагента сбоку.

## Обязательные проверки (`vitest`, `svelte-check`, `eslint`, `vite build`)

- Unit-тесты сторов (`vitest`):
  - `shell.delta(seq=105)` НЕ мешает применению `session.events(seq=104)` той же ноды;
  - переключение с сессии A на B сбрасывает `activeSubId` и отбрасывает запоздалые кадры A;
  - `shell.snapshot(nodeId=mac)` обновляет только срез `mac`, не трогая `home-vm`;
  - ретрай ввода из композера использует исходный `intakeCommandId`;
  - ответ на диалог `requestId-A` не затрагивает одновременно открытый `requestId-B`.
- Чистый `vite build` в `web/dist/` (готово для `go:embed`).
