package buildinfo

// These defaults are overridden by the release build's linker flags.
var (
	Version = "dev"
	Commit  = "unknown"
	BuiltAt = ""
)

type Info struct {
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	BuiltAt       string `json:"builtAt"`
	SchemaVersion int64  `json:"schemaVersion,omitempty"`
}

func Current() Info {
	return Info{Version: Version, Commit: Commit, BuiltAt: BuiltAt}
}
