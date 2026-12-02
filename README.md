# zavod-next

**ZAVOD v2** — чистая инженерная пересборка ZAVOD по принципам **Simple Design / KISS, SOLID, YAGNI, Clean Architecture и Clean Code**: единый самодостаточный Go-сервер на каждой машине (автономные локальные сессии + мультинодовый Hub-роутер), multi-project task workspaces поверх `agent-kit`, inline X-Ray наблюдаемость агентов и субагентов, единый Svelte 5 UI для `pi`, `codex`, `agy` (и `claude`).

## Документация

- [docs/SPEC.md](docs/SPEC.md) — полная спецификация (принципы разработки, топология, инварианты, стек, модель данных, план Gate 0 → Gate 1 пилота → Gate 2, критерии приёмки).
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — слои Clean Architecture, граф зависимостей, Go-порты `internal/domain`, WS-контракт и DAG волн выполнения.
- [docs/specs/README.md](docs/specs/README.md) — 7 самодостаточных мини-спек (`00`..`06`) с непересекающимися зонами владения для параллельного запуска в Swarm.

## Статус

Спецификация (Draft v3), контракты модулей и мини-спеки для Swarm готовы.  
**Предварительное условие для старта Gate 0:** установка Go 1.24+ на хост (сейчас на `homelab` установлен Node v24.21.0, Go в `PATH` отсутствует).
