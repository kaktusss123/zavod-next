package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

// Pi loads extensions from disk, including on reload. Keep this one private
// for the lifetime of the process, outside the agent workspace and Pi profile.
func sessionMCPExtension(workspace string) (string, func(), error) {
	mcp, err := transport.SessionMCP(workspace)
	if err != nil {
		return "", nil, err
	}
	config, err := json.Marshal(mcp)
	if err != nil {
		return "", nil, err
	}
	source := `export default function (pi) {
  pi.registerMcpServer("zavod", { ...` + string(config) + `, exposure: "direct" });
}
`
	dir, err := os.MkdirTemp("", "zavod-pi-")
	if err != nil {
		return "", nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = os.Remove(dir)
		return "", nil, err
	}
	const filename = "zavod.mjs"
	cleanup := sync.OnceFunc(func() {
		_ = root.Chmod(".", 0700)
		_ = root.Remove(filename)
		_ = root.Close()
		_ = os.Remove(dir)
	})
	if err = root.WriteFile(filename, []byte(source), 0400); err == nil {
		err = root.Chmod(".", 0500)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return filepath.Join(dir, filename), cleanup, nil
}
