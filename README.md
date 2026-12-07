# zavod-next

**ZAVOD v2** — чистая инженерная пересборка ZAVOD по принципам **Simple Design / KISS, SOLID, YAGNI, Clean Architecture и Clean Code**: единый самодостаточный Go-сервер на каждой машине (автономные локальные сессии + мультинодовый Hub-роутер), multi-project task workspaces поверх `agent-kit`, inline X-Ray наблюдаемость агентов и субагентов, единый Svelte 5 UI для `pi`, `codex`, `agy` (и `claude`).

## Документация

- [docs/DEPLOY.md](docs/DEPLOY.md) — релизы, установка на homelab и ручное обновление на macOS.
- [docs/SPEC.md](docs/SPEC.md) — архитектурная спецификация (принципы разработки, топология, инварианты, стек, модель данных, критерии приёмки и границы MVP).
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — матрица операций REST, слои Clean Architecture, граф зависимостей, Go-порты (`Store`, `AuthPeerStore`, `EngineService`, `HarnessDriver`, `WorkspaceInspector`), адресная доставка и WS-контракт.
- [docs/DESIGN.md](docs/DESIGN.md) — правила интерфейса, доставки, чтения, списков, границ пилота и сценарии приёмки.
- [docs/specs/README.md](docs/specs/README.md) — мини-спеки модулей (`00`..`06`) с границами пакетов и тестами.

## Статус

В репозитории реализованы Go-сервер, хранилище SQLite WAL, движок сессий с адресной доставкой и защищённым возобновлением очереди, драйверы `pi`, `codex` и `agy`, HTTP/WS/Peer транспорт и Svelte 5 UI. Границы пилота и задачи последующих этапов зафиксированы в [docs/SPEC.md](docs/SPEC.md) и [docs/design/support.md](docs/design/support.md).
