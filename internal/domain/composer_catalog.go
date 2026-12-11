package domain

import "context"

// ProjectFileMatch represents a single file discovered inside an attached or selected project root.
type ProjectFileMatch struct {
	ProjectName string
	Path        string
	FullPath    string
}

// ProjectFileSearchResult is a bounded, ranked list of files matching a composer `@` query.
type ProjectFileSearchResult struct {
	Files     []ProjectFileMatch
	Truncated bool
}

// HarnessCommandKind classifies an item returned in a harness `/` catalog.
type HarnessCommandKind string

const (
	HarnessCommandKindCommand HarnessCommandKind = "command"
	HarnessCommandKindSkill   HarnessCommandKind = "skill"
	HarnessCommandKindPrompt  HarnessCommandKind = "prompt"
)

// HarnessCommandItem describes a slash command, skill, or prompt template available in a harness.
type HarnessCommandItem struct {
	Name        string
	Command     string
	Kind        HarnessCommandKind
	Source      string
	OwnerLabel  string
	ActionHint  string
	Description string
}

// HarnessCommandCatalog lists slash commands and skills discovered for a harness on a node.
type HarnessCommandCatalog struct {
	Harness  string
	Commands []HarnessCommandItem
}

// ComposerCatalogService serves `@` file autocomplete and `/` harness command/skill discovery.
type ComposerCatalogService interface {
	SearchSessionFiles(ctx context.Context, sessionID, query string, limit int) (ProjectFileSearchResult, error)
	SearchProjectFiles(ctx context.Context, projectPaths []string, query string, limit int) (ProjectFileSearchResult, error)
	ListHarnessCommands(ctx context.Context, harness, sessionID string, projectPaths []string) (HarnessCommandCatalog, error)
}
