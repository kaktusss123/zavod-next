package domain

// ProjectBranches describes the local view of a project's Git refs.
type ProjectBranches struct {
	Current   string      `json:"current"`
	Upstream  string      `json:"upstream"`
	Branches  []string    `json:"branches"`
	Kind      ProjectKind `json:"kind"`
	Truncated bool        `json:"truncated"`
}

// SessionGitOptions applies only while preparing a new session.
type SessionGitOptions struct {
	SyncRepos     bool              `json:"syncRepos,omitempty"`
	BaseByProject map[string]string `json:"baseByProject,omitempty"`
}

// ProjectPreparationError identifies a project that needs attention before launch.
// Updated records fast-forwards already applied to other working copies.
type ProjectPreparationError struct {
	Path    string   `json:"path"`
	Reason  string   `json:"reason"`
	Ref     string   `json:"ref,omitempty"`
	Message string   `json:"message"`
	Updated []string `json:"updated,omitempty"`
}

func (e *ProjectPreparationError) Error() string { return e.Message }
func (e *ProjectPreparationError) Unwrap() error { return ErrBadRequest }
