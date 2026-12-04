# zavod-next

**ZAVOD v2** — чистая инженерная пересборка ZAVOD по принципам **Simple Design / KISS, SOLID, YAGNI, Clean Architecture и Clean Code**: единый самодостаточный Go-сервер на каждой машине (автономные локальные сессии + мультинодовый Hub-роутер), multi-project task workspaces поверх `agent-kit`, inline X-Ray наблюдаемость агентов и субагентов, единый Svelte 5 UI для `pi`, `codex`, `agy` (и `claude`).

## Документация

- [docs/DEPLOY.md](docs/DEPLOY.md) — релизы, установка на homelab и ручное обновление на macOS.
- [docs/SPEC.md](docs/SPEC.md) — полная спецификация (принципы разработки, топология, инварианты, стек, модель данных, план Gate 0 → Gate 1 пилота → Gate 2, критерии приёмки).
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — матрица операций, слои Clean Architecture, граф зависимостей, Go-порты (`Store`, `AuthPeerStore`, `EngineService`, `HarnessDriver`, `WorkspaceInspector`) и WS-контракт.
- [docs/specs/README.md](docs/specs/README.md) — 7 самодостаточных мини-спек (`00`..`06`) с чётким владением файлами и волнами для параллельного запуска в Swarm.

## Статус

Спецификация, контракты модулей и мини-спеки готовы к старту **Gate 0** ([docs/specs/00-gate0-codegen.md](docs/specs/00-gate0-codegen.md)) на Go 1.27.4 + Node 24.
