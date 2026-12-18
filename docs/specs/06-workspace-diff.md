# Мини-спека 06: Workspace, `os.OpenRoot`, граница доверия `session_projects` и Local Git Diff

> Историческое задание пилота. Правила чтения ниже изменились. Сейчас обычные локальные файлы доступны и по абсолютному пути, а символическая ссылка за пределы проекта сама по себе не означает отказ. Для текущих изменений см. [границы доступа](../SPEC.md#57-граница-доверия-проектов-attach-и-detach) и [проверки чтения](../../internal/workspace/files_test.go).

**Волна:** Wave 2 (параллельно с 04)  
**Зона владения:** `internal/workspace/`  
**Контракт:** реализует `domain.WorkspaceInspector` из `internal/domain`

## Цель

Безопасная работа с нейтральной папкой задачи, подтверждёнными проектами, проекцией `agent-kit` и локальным `git diff` с защитой от TOCTOU-подмены симлинков в момент чтения файла и запуска Git.

## Требования

1. **Нейтральная папка сессии и односторонний манифест:**
   - `EnsureSessionDir(sessionID)` создаёт `<dataDir>/sessions/<sessionID>/` и `uploads/` (`0700`).
   - `SyncAgentManifest(sessionDir, projects)` атомарно (`tmp + fsync + rename`) записывает `workspace.json` и `AGENTS.md` из списка `projects` SQLite и **никогда не читает их обратно**.
2. **TOCTOU-безопасное чтение файлов (`os.OpenRoot`, F3):**
   - `CanonicalizeProject` резолвит и проверяет канонический путь директории.
   - `ReadAuthorizedFile` открывает разрешённый корень (`sessionDir` или конкретный `projects[i].CanonicalPath`) через **`os.OpenRoot(root)`** (стандартная библиотека Go 1.24+, ядерная защита от выхода за корень и подмены симлинка между проверкой и открытием!), читает файл через `root.Open(relPath)` с лимитом 2 MiB и детекцией бинарников.
3. **Проекция `agent-kit` и локальный `git diff`:**
   - Перед запуском `git` в `InspectWorkspace` / `LocalDiff` проверяется и открывается сам целевой каталог проекта (и его `.git`/worktree-привязка) с очищенным окружением (`GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, таймаут 5s, лимит вывода 2 MiB).
   - Никаких мутаций git (`checkout`, `worktree add/remove`, `pull` — этим управляет `agent-kit`).

## Обязательные тесты (`go test -race ./internal/workspace/...`)

- Подмена `workspace.json` не расширяет область `ReadAuthorizedFile` и `LocalDiff`.
- Симлинк внутри прикреплённого проекта, указывающий за пределы корня (включая вложенные пути `a/b/link`), отклоняется `os.OpenRoot` → `domain.ErrForbidden`.
- Проверка поведения при замене подкаталога на симлинк (ошибка `ErrForbidden`, без чтения файла вне корня).
- `LocalDiff` корректно показывает staged, unstaged и untracked файлы в обычном git-репо и в linked worktree (`git worktree add`).
