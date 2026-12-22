package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/updater"
	"github.com/kaktusss123/zavod-next/internal/zavodmcp"
)

const (
	defaultListenAddr = "127.0.0.1:7420"
	defaultHubHintURL = "http://127.0.0.1:7420"
	peerConfigFile    = "peer.json"
	runtimeInfoFile   = "runtime.json"
	sqliteDBFile      = "zavod.sqlite"
)

type peerConfig = peer.OutboundPeerConfig

type restartForUpdateError struct {
	plan *updater.RestartPlan
}

func (e *restartForUpdateError) Error() string {
	return "restarting to apply update"
}

func main() {
	drivertransport.MaybeRunWatchdog()
	os.Exit(mainExit())
}

func mainExit() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var restartErr *restartForUpdateError
		if errors.As(err, &restartErr) && restartErr.plan != nil {
			stop()
			if execErr := updater.FinalizeSwapAndExec(restartErr.plan, os.Args, os.Environ()); execErr != nil {
				fmt.Fprintf(os.Stderr, "zavod: finalize update restart: %v\n", execErr)
				return 1
			}
			return 0
		}
		fmt.Fprintf(os.Stderr, "zavod: %v\n", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printRootUsage(stdout)
		return nil
	}

	switch args[0] {
	case "-h", "--help", "help":
		printRootUsage(stdout)
		return nil
	case "version", "--version":
		return runVersion(args[1:], stdout, stderr)
	case "mcp":
		if len(args) != 3 || args[1] != "--session-dir" || !filepath.IsAbs(args[2]) {
			return errors.New("usage: zavod mcp --session-dir <absolute directory>")
		}
		var socket string
		if info, _ := loadRuntimeInfo(filepath.Dir(filepath.Dir(args[2]))); info != nil {
			socket = info.MCPSocket
		}
		return zavodmcp.Serve(ctx, args[2], socket)
	case "serve":
		return runServe(ctx, args[1:], stdout, stderr)
	case "peer":
		return runPeer(ctx, args[1:], stdout, stderr)
	case "auth":
		return runAuth(ctx, args[1:], stdout, stderr)
	default:
		printRootUsage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printRootUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `zavod — self-contained AI agent workspace server and peer hub/node

Usage:
  zavod <command> [flags]

Commands:
  version       Print executable build metadata (also --version)
  mcp           Serve session tools over stdio (started by Zavod)
  serve         Start the HTTP/WS server, embedded UI, and optional peer tunnel
  peer invite   Create a one-time pairing invite for a remote node
  peer join     Pair this node with a Hub and save credentials to peer.json
  peer list     List paired peers from local SQLite
  peer revoke   Revoke a paired peer (in SQLite or live on a running Hub)
  auth link     Create a revocable operator login link
  auth revoke   Revoke an operator auth session

Run "zavod <command> --help" for command-specific flags.
`)
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ".zavod-next"
	}
	return filepath.Join(home, ".zavod-next")
}

func expandDataDir(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" {
		dir = defaultDataDir()
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if dir == "~" {
			dir = home
		} else {
			dir = filepath.Join(home, dir[2:])
		}
	}
	return filepath.Clean(dir), nil
}

func defaultHostname() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "zavod-node"
	}
	return strings.TrimSpace(host)
}

func openStore(ctx context.Context, dataDir string) (*store.Store, error) {
	dir, err := expandDataDir(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory %q: %w", dir, err)
	}
	return store.Open(ctx, filepath.Join(dir, sqliteDBFile))
}

func loadPeerConfig(dataDir string) (*peerConfig, error) {
	path := filepath.Join(dataDir, peerConfigFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg peerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

func savePeerConfig(dataDir string, cfg peerConfig) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal peer config: %w", err)
	}
	raw = append(raw, '\n')

	target := filepath.Join(dataDir, peerConfigFile)
	tmp, err := os.CreateTemp(dataDir, ".peer-*.json")
	if err != nil {
		return "", fmt.Errorf("create temp peer config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp peer config: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp peer config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp peer config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return "", fmt.Errorf("rename peer config to %s: %w", target, err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return "", fmt.Errorf("chmod %s: %w", target, err)
	}
	return target, nil
}
