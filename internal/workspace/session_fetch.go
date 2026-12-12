package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const sessionFetchTimeout = 30 * time.Second

// Use disposable refs and config for network I/O. Only the verified object
// store is shared. In particular no project-defined credential helper, SSH
// command, URL rewrite, or fetch refspec runs with the node's credentials.
func (i *Inspector) fetchSessionRefs(ctx context.Context, vp *verifiedProject, url, head, base, task string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionFetchTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "zavod-fetch-")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	objects := filepath.Join(vp.gitDirPath, "objects")
	info, err := os.Lstat(objects)
	if err != nil || !info.IsDir() {
		return "", "", domain.ErrForbidden
	}
	run := func(args ...string) (string, error) {
		if err := vp.verifyUnchanged(); err != nil {
			return "", err
		}
		current, err := os.Lstat(objects)
		if err != nil || !os.SameFile(info, current) {
			return "", domain.ErrForbidden
		}
		cmd := exec.CommandContext(ctx, i.gitBin, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = dir
		configureSubprocessGroup(cmd)
		cmd.Env = []string{"GIT_ALLOW_PROTOCOL=http:https:ssh", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GCM_INTERACTIVE=never", "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=10", "GIT_NO_LAZY_FETCH=1"}
		for _, key := range []string{"PATH", "HOME", "SSH_AUTH_SOCK", "XDG_CONFIG_HOME", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy"} {
			if val, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+val)
			}
		}
		if args[0] != "init" {
			cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+objects)
		}
		out := &limitedWriter{limit: maxGitFileBytes}
		cmd.Stdout = out
		if err := cmd.Run(); err != nil {
			return "", err
		}
		if out.buf.Len() == out.limit {
			return "", errors.New("fetch output exceeded limit")
		}
		return strings.TrimSpace(out.buf.String()), nil
	}
	format := "sha1"
	if len(head) == 64 {
		format = "sha256"
	}
	if _, err := run("init", "--bare", "--template=", "--object-format="+format); err != nil {
		return "", "", err
	}
	if head != "" {
		if _, err := run("update-ref", "refs/zavod/checkout", head); err != nil {
			return "", "", err
		}
	}
	// Discover a remote-only task without downloading every branch with
	// the same prefix. The SHA still comes from the actual fetch below.
	args := []string{"ls-remote", "--refs", "--heads", "--", url, localPrefix + base}
	if task != "" && task != base {
		args = append(args, localPrefix+task)
	}
	list, err := run(args...)
	if err != nil {
		return "", "", err
	}
	found := ""
	for line := range strings.SplitSeq(list, "\n") {
		_, ref, _ := strings.Cut(line, "\t")
		if task != "" && ref == localPrefix+task {
			found = task
			break
		}
		if ref == localPrefix+base {
			found = base
		}
	}
	if found == "" {
		return "", "", nil
	}
	if _, err := run("fetch", "--quiet", "--no-tags", "--no-recurse-submodules",
		"--no-write-fetch-head", "--no-auto-maintenance", "--no-write-commit-graph",
		"--refmap=", "--", url, localPrefix+found+":refs/zavod/fetched"); err != nil {
		return "", "", err
	}
	sha, err := run("rev-parse", "--verify", "refs/zavod/fetched^{commit}")
	if found == task && task != base {
		return "", sha, err
	}
	return sha, "", err
}

func (i *Inspector) publishTracking(ctx context.Context, vp *verifiedProject, ref branchInfo, sha string) error {
	if sha == ref.sha {
		return nil
	}
	old := ref.sha
	if old == "" {
		old = strings.Repeat("0", len(sha))
	}
	if _, err := i.runGit(ctx, vp, maxGitFileBytes, "update-ref", "--no-deref", ref.name, sha, old); err != nil {
		return preparationFailure(vp, err, "changed", ref.name)
	}
	return nil
}
