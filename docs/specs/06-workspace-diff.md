# Мини-спека 06: Workspace, граница доверия `session_projects`, `agent-kit` и Local Git Diff

**Волна:** Wave 2 (параллельно с 04)  
**Зона владения:** `internal/workspace/`  
**Контракт:** реализует `domain.WorkspaceInspector` из `internal/domain`

## Цель

Обеспечить безопасную работу с нейтральной папкой задачи, прикреплёнными проектами, проекцией `agent-kit` и локальным `git diff` с железной границей доверия (подмена `workspace.json` или симлинка агентом не даёт доступа к чужим директориям).

## Требования

1. **Нейтральная папка сессии и односторонний манифест:**
   - `EnsureSessionDir(sessionID)` создаёт `<dataDir>/sessions/<sessionID>/` и `uploads/` с правами `0700`.
   - `SyncAgentManifest(sessionDir, projects)` **атомарно (tmp + fsync + rename)** записывает `workspace.json` и `AGENTS.md` на основе списка `projects` из SQLite.
   - `workspace.json` **никогда не читается обратно** ни для проверок прав, ни для построения списка проектов.
2. **Канонизация и проверка путей (`CanonicalizeProject`, `ReadAuthorizedFile`):**
   - `CanonicalizeProject` проверяет существование директории, резолвит `filepath.EvalSymlinks` и сохраняет канонический путь.
   - `ReadAuthorizedFile` резолвит целевой путь через `EvalSymlinks` и гарантирует, что он строго внутри `sessionDir` или одного из `projects[].CanonicalPath` (отказ `domain.ErrForbidden` при выходе через `..` или симлинк, ограничение размера ответа 2 MiB, защита от бинарных файлов).
3. **Проекция `agent-kit` и локальный `git diff`:**
   - `InspectWorkspace` для каждого прикреплённого проекта читает git-ветку, HEAD SHA, наличие dirty-изменений, факт linked worktree (`.git` файл) и метаданные задачи `agent-kit` (read-only).
   - `LocalDiff` запускает `git` с жёстко очищенным окружением (`GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, таймаут 5s, лимит вывода 2 MiB) и возвращает структурированный список изменённых файлов (`added/modified/deleted/untracked`, `+lines/-lines`, унифицированный diff по запросу или с обрезкой больших файлов).
   - Никаких мутаций git-репозиториев (никаких `git checkout`, `git worktree add/remove`, `git pull` в MVP — worktrees управляет `agent-kit`).

## Обязательные тесты (`go test -race ./internal/workspace/...`)

- Подмена `workspace.json` (добавление `/etc` или другого репо) не влияет на `ReadAuthorizedFile` и `LocalDiff`.
- Симлинк внутри прикреплённого проекта, указывающий за его пределы, отклоняется `domain.ErrForbidden`.
- `LocalDiff` корректно показывает staged, unstaged и untracked файлы в реальном временном git-репо и linked worktree (созданном через `git worktree add`).
- Большой бинарный/многомегабайтный файл корректно обрезается без OOM.
