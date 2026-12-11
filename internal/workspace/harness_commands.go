package workspace

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxSkillHeaderBytes = 4096
	maxSkillsPerRoot    = 150
	maxDescriptionRunes = 160
)

type skillScanRoot struct {
	dir              string
	projectCanonRoot string
	source           string
	kind             domain.HarnessCommandKind
	prefix           string
	actionHint       string
	ownerLabel       string
	mode             string // "skills" (*/SKILL.md) or "prompts" (*.md)
}

// ListHarnessCommands discovers built-in slash commands, user-global skills/prompts,
// and project-local skills/prompts for the requested harness strictly read-only.
func (i *Inspector) ListHarnessCommands(
	ctx context.Context,
	harness string,
	projects []domain.ProjectRef,
) (domain.HarnessCommandCatalog, error) {
	if err := ctx.Err(); err != nil {
		return domain.HarnessCommandCatalog{}, err
	}

	h := strings.ToLower(strings.TrimSpace(harness))
	ownerLabel, builtins, ok := builtinHarnessCommands(h)
	if !ok {
		return domain.HarnessCommandCatalog{}, fmt.Errorf("%w: unsupported harness %q", domain.ErrBadRequest, harness)
	}

	byCmd := make(map[string]domain.HarnessCommandItem, len(builtins)+32)
	priorityByCmd := make(map[string]int, len(builtins)+32)
	addItem := func(item domain.HarnessCommandItem, prio int) {
		key := strings.ToLower(strings.TrimSpace(item.Command))
		if key == "" {
			return
		}
		if prevPrio, exists := priorityByCmd[key]; exists && prevPrio > prio {
			return
		}
		byCmd[key] = item
		priorityByCmd[key] = prio
	}

	for _, b := range builtins {
		addItem(b, 1)
	}

	homeDir := i.resolveHomeDir()
	var roots []skillScanRoot
	if homeDir != "" {
		switch h {
		case "agy":
			roots = append(roots,
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/",
					actionHint: "навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".gemini", "config", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/",
					actionHint: "навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".agents", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/",
					actionHint: "навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
			)
		case "codex":
			roots = append(roots,
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".codex", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/",
					actionHint: "навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".agents", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/",
					actionHint: "навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".codex", "prompts"),
					source:     "user",
					kind:       domain.HarnessCommandKindPrompt,
					prefix:     "/",
					actionHint: "шаблон промпта",
					ownerLabel: ownerLabel,
					mode:       "prompts",
				},
			)
		case "pi":
			roots = append(roots,
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".pi", "agent", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/skill:",
					actionHint: "раскроет навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".agents", "skills"),
					source:     "user",
					kind:       domain.HarnessCommandKindSkill,
					prefix:     "/skill:",
					actionHint: "раскроет навык",
					ownerLabel: ownerLabel,
					mode:       "skills",
				},
				skillScanRoot{
					dir:        filepath.Join(homeDir, ".pi", "agent", "prompts"),
					source:     "user",
					kind:       domain.HarnessCommandKindPrompt,
					prefix:     "/",
					actionHint: "шаблон промпта",
					ownerLabel: ownerLabel,
					mode:       "prompts",
				},
			)
		}
	}

	seenProjectPaths := make(map[string]struct{}, len(projects))
	for _, p := range projects {
		if strings.TrimSpace(p.CanonicalPath) == "" {
			continue
		}
		vp, err := verifyProjectDir(p)
		if err != nil {
			continue
		}
		canon := vp.canonicalPath
		vp.close()
		if _, dup := seenProjectPaths[canon]; dup {
			continue
		}
		seenProjectPaths[canon] = struct{}{}

		switch h {
		case "agy":
			roots = append(roots,
				skillScanRoot{dir: filepath.Join(canon, ".gemini", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
				skillScanRoot{dir: filepath.Join(canon, ".agents", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
			)
		case "codex":
			roots = append(roots,
				skillScanRoot{dir: filepath.Join(canon, ".codex", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
				skillScanRoot{dir: filepath.Join(canon, ".agents", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
			)
		case "pi":
			roots = append(roots,
				skillScanRoot{dir: filepath.Join(canon, ".pi", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/skill:", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
				skillScanRoot{dir: filepath.Join(canon, ".agents", "skills"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindSkill, prefix: "/skill:", actionHint: "навык проекта", ownerLabel: ownerLabel, mode: "skills"},
				skillScanRoot{dir: filepath.Join(canon, ".pi", "prompts"), projectCanonRoot: canon, source: "project", kind: domain.HarnessCommandKindPrompt, prefix: "/", actionHint: "шаблон проекта", ownerLabel: ownerLabel, mode: "prompts"},
			)
		}
	}

	for _, sr := range roots {
		if err := ctx.Err(); err != nil {
			return domain.HarnessCommandCatalog{}, err
		}
		if i.isProtectedSecretPath(sr.dir) {
			continue
		}
		prio := 2
		if sr.source == "project" {
			prio = 3
		}
		for _, item := range i.scanCommandRoot(sr) {
			addItem(item, prio)
		}
	}

	items := make([]domain.HarnessCommandItem, 0, len(byCmd))
	for _, item := range byCmd {
		items = append(items, item)
	}
	sort.Slice(items, func(a, b int) bool {
		ra := commandSortRank(items[a])
		rb := commandSortRank(items[b])
		if ra != rb {
			return ra < rb
		}
		return strings.ToLower(items[a].Command) < strings.ToLower(items[b].Command)
	})

	return domain.HarnessCommandCatalog{
		Harness:  h,
		Commands: items,
	}, nil
}

func commandSortRank(item domain.HarnessCommandItem) int {
	switch {
	case item.Source == "builtin":
		return 0
	case item.Source == "project":
		return 1
	case item.Kind == domain.HarnessCommandKindPrompt:
		return 2
	default:
		return 3
	}
}

func builtinHarnessCommands(h string) (string, []domain.HarnessCommandItem, bool) {
	switch h {
	case "agy":
		return "AGY", []domain.HarnessCommandItem{
			{Name: "plan", Command: "/plan", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Пошаговое планирование задачи перед выполнением"},
			{Name: "compact", Command: "/compact", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Сжать и суммировать контекст диалога"},
			{Name: "goal", Command: "/goal", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Автономный режим до полного достижения цели"},
			{Name: "grill-me", Command: "/grill-me", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Интерактивное интервью для проработки плана"},
			{Name: "boost", Command: "/boost", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Глубокий анализ, несколько точек зрения и строгая проверка"},
			{Name: "teamwork", Command: "/teamwork", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Запустить команду автономных агентов"},
			{Name: "browser", Command: "/browser", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Работа с веб-приложениями в браузере"},
			{Name: "learn", Command: "/learn", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "AGY", ActionHint: "команда среды", Description: "Закрепить правило или поведение на будущее"},
		}, true
	case "codex":
		return "Codex", []domain.HarnessCommandItem{
			{Name: "review", Command: "/review", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Провести ревью текущих изменений или ветки"},
			{Name: "plan", Command: "/plan", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Составить план без правок кода"},
			{Name: "compact", Command: "/compact", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Сжать историю диалога для экономии контекста"},
			{Name: "diff", Command: "/diff", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Показать текущие изменения в репозитории"},
			{Name: "status", Command: "/status", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Показать статус текущей сессии Codex"},
			{Name: "clear", Command: "/clear", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Очистить текущий контекст диалога"},
			{Name: "init", Command: "/init", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Codex", ActionHint: "команда среды", Description: "Создать AGENTS.md для текущего репозитория"},
		}, true
	case "pi":
		return "Pi", []domain.HarnessCommandItem{
			{Name: "compact", Command: "/compact", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Сжать историю диалога в компактное резюме"},
			{Name: "new", Command: "/new", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Начать новую ветку разговора в сессии"},
			{Name: "tree", Command: "/tree", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Показать дерево веток диалога"},
			{Name: "fork", Command: "/fork", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Ответвить диалог от выбранного сообщения"},
			{Name: "name", Command: "/name", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Задать заголовок сессии"},
			{Name: "export", Command: "/export", Kind: domain.HarnessCommandKindCommand, Source: "builtin", OwnerLabel: "Pi", ActionHint: "команда среды", Description: "Экспортировать сессию в HTML"},
		}, true
	default:
		return "", nil, false
	}
}

func (i *Inspector) scanCommandRoot(sr skillScanRoot) []domain.HarnessCommandItem {
	resolvedRoot, err := filepath.EvalSymlinks(sr.dir)
	if err != nil {
		return nil
	}
	if i.isProtectedSecretPath(resolvedRoot) {
		return nil
	}
	if sr.projectCanonRoot != "" && !isSameOrSubpath(resolvedRoot, sr.projectCanonRoot) {
		return nil
	}
	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		return nil
	}
	out := make([]domain.HarnessCommandItem, 0, min(len(entries), 32))
	count := 0
	for _, entry := range entries {
		if count >= maxSkillsPerRoot {
			break
		}
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}

		var candidatePath string
		var fallbackName string
		if sr.mode == "skills" {
			skillDir := filepath.Join(resolvedRoot, name)
			info, statErr := os.Stat(skillDir)
			if statErr != nil || !info.IsDir() {
				continue
			}
			resolvedDir, evalErr := filepath.EvalSymlinks(skillDir)
			if evalErr != nil || i.isProtectedSecretPath(resolvedDir) {
				continue
			}
			if sr.projectCanonRoot != "" && !isSameOrSubpath(resolvedDir, sr.projectCanonRoot) {
				continue
			}
			candidatePath = filepath.Join(resolvedDir, "SKILL.md")
			fallbackName = name
		} else {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".md") {
				continue
			}
			candidatePath = filepath.Join(resolvedRoot, name)
			fallbackName = strings.TrimSuffix(name, filepath.Ext(name))
		}

		resolvedTarget, evalErr := filepath.EvalSymlinks(candidatePath)
		if evalErr != nil || i.isProtectedSecretPath(resolvedTarget) {
			continue
		}
		if sr.projectCanonRoot != "" && !isSameOrSubpath(resolvedTarget, sr.projectCanonRoot) {
			continue
		}

		headerBytes, readErr := readFilePrefix(resolvedTarget, maxSkillHeaderBytes)
		if readErr != nil {
			continue
		}
		metaName, metaDesc := parseMarkdownFrontmatter(string(headerBytes))
		tokenName := sanitizeCommandToken(metaName)
		if tokenName == "" {
			tokenName = sanitizeCommandToken(fallbackName)
		}
		if tokenName == "" {
			continue
		}

		count++
		out = append(out, domain.HarnessCommandItem{
			Name:        tokenName,
			Command:     sr.prefix + tokenName,
			Kind:        sr.kind,
			Source:      sr.source,
			OwnerLabel:  sr.ownerLabel,
			ActionHint:  sr.actionHint,
			Description: truncateRunes(metaDesc, maxDescriptionRunes),
		})
	}
	return out
}

func readFilePrefix(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func parseMarkdownFrontmatter(text string) (name string, description string) {
	trimmed := strings.TrimPrefix(text, "\uFEFF")
	if !strings.HasPrefix(trimmed, "---\n") && !strings.HasPrefix(trimmed, "---\r\n") {
		return "", ""
	}
	lines := strings.Split(trimmed, "\n")
	var currentMultilineKey string
	var multilineParts []string

	flushMultiline := func() {
		if currentMultilineKey == "description" && description == "" && len(multilineParts) > 0 {
			description = strings.TrimSpace(strings.Join(multilineParts, " "))
		}
		currentMultilineKey = ""
		multilineParts = nil
	}

	for idx := 1; idx < len(lines); idx++ {
		rawLine := strings.TrimRight(lines[idx], "\r")
		if strings.TrimSpace(rawLine) == "---" {
			flushMultiline()
			break
		}
		if currentMultilineKey != "" {
			if strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t") || strings.TrimSpace(rawLine) == "" {
				if part := strings.TrimSpace(rawLine); part != "" {
					multilineParts = append(multilineParts, part)
				}
				continue
			}
			flushMultiline()
		}
		key, val, hasColon := strings.Cut(rawLine, ":")
		if !hasColon {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(key))
		v := strings.TrimSpace(val)
		if v == ">" || v == "|-" || v == ">-" || v == "|" {
			currentMultilineKey = k
			multilineParts = nil
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "name":
			if name == "" {
				name = v
			}
		case "description":
			if description == "" {
				description = v
			}
		}
	}
	flushMultiline()
	return name, description
}

func sanitizeCommandToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 80 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' || r == '\\' || r == '`' {
			return ""
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}
