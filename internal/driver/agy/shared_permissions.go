package agy

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	sharedConfigName     = "config.json"
	maxSharedConfigBytes = 4 << 20
)

var (
	errSharedRead     = errors.New("cannot read agy Shared profile")
	errSharedWrite    = errors.New("cannot save agy Shared profile")
	errSharedConflict = fmt.Errorf("%w: agy Shared profile changed, reload before saving", domain.ErrConflict)
)

// Keep unrelated settings as raw JSON, including numbers beyond float64 precision.
// Only the three permission lists cross the driver boundary.
type sharedProfile struct {
	Settings struct {
		Grants struct {
			Allow []string       `json:"allow,omitzero"`
			Ask   []string       `json:"ask,omitzero"`
			Deny  []string       `json:"deny,omitzero"`
			Other jsontext.Value `json:",embed"`
		} `json:"globalPermissionGrants"`
		Other jsontext.Value `json:",embed"`
	} `json:"userSettings"`
	Other jsontext.Value `json:",embed"`
}

func (p *sharedProfile) state(data []byte) domain.AgySharedPermissions {
	g := p.Settings.Grants
	return domain.AgySharedPermissions{
		Allow:   g.Allow,
		Ask:     g.Ask,
		Deny:    g.Deny,
		Version: sharedVersion(data),
	}
}

func sharedVersion(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Pin the node user's ~/.gemini/config. A launch override supplied through
// the UI must never select an arbitrary directory for profile writes.
func (d *Driver) sharedDir(create bool) (int, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return -1, errSharedRead
	}
	for _, env := range []map[string]string{d.cfg.ExtraEnv, d.currentLaunchSpec().Env} {
		if h, set := env["HOME"]; set && h != home {
			return -1, fmt.Errorf("%w: custom agy HOME", domain.ErrUnsupportedCapability)
		}
	}

	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW
	fd, err := unix.Open(home, flags, 0)
	if err != nil {
		return -1, errSharedRead
	}
	for _, part := range []string{".gemini", "config"} {
		if create {
			if err := unix.Mkdirat(fd, part, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(fd)
				return -1, errSharedWrite
			}
		}
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if errors.Is(err, unix.ENOENT) && !create {
			return -1, nil
		}
		if err != nil {
			return -1, errSharedRead
		}
		fd = next
	}
	return fd, nil
}

func readSharedConfig(dir int, forUpdate bool) ([]byte, error) {
	mode := unix.O_RDONLY
	if forUpdate {
		// An atomic rename alone would silently replace a read-only profile.
		mode = unix.O_RDWR
	}
	fd, err := unix.Openat(dir, sharedConfigName, mode|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, errSharedRead
	}
	f := os.NewFile(uintptr(fd), sharedConfigName)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || forUpdate && info.Mode().Perm()&0200 == 0 {
		return nil, errSharedRead
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSharedConfigBytes+1))
	if err != nil || len(data) > maxSharedConfigBytes || len(data) == 0 {
		return nil, errSharedRead
	}
	return data, nil
}

func (d *Driver) sharedProfile() (sharedProfile, domain.AgySharedPermissions, error) {
	var profile sharedProfile
	// Omitted lists are empty. Explicit nulls are not lists and must not be
	// silently overwritten with a replacement profile.
	g := &profile.Settings.Grants
	g.Allow, g.Ask, g.Deny = []string{}, []string{}, []string{}
	dir, err := d.sharedDir(false)
	if err != nil {
		return profile, domain.AgySharedPermissions{}, err
	}
	if dir < 0 {
		return profile, profile.state(nil), nil
	}
	defer func() { _ = unix.Close(dir) }()
	raw, err := readSharedConfig(dir, false)
	if err != nil {
		return profile, domain.AgySharedPermissions{}, err
	}
	if raw != nil && (jsontext.Value(raw).Kind() != '{' || json.Unmarshal(raw, &profile) != nil ||
		g.Allow == nil || g.Ask == nil || g.Deny == nil ||
		slices.Contains(g.Allow, "") || slices.Contains(g.Ask, "") || slices.Contains(g.Deny, "")) {
		return profile, domain.AgySharedPermissions{}, fmt.Errorf("%w: invalid agy Shared profile", domain.ErrBadRequest)
	}
	return profile, profile.state(raw), nil
}

func (d *Driver) GetAgySharedPermissions(ctx context.Context) (domain.AgySharedPermissions, error) {
	if err := ctx.Err(); err != nil {
		return domain.AgySharedPermissions{}, err
	}
	_, state, err := d.sharedProfile()
	return state, err
}

func (d *Driver) UpdateAgySharedPermissions(ctx context.Context, req domain.UpdateAgySharedPermissionsRequest) (domain.AgySharedPermissions, error) {
	var empty domain.AgySharedPermissions
	if req.ExpectedVersion == "" || req.Allow == nil || req.Ask == nil || req.Deny == nil {
		return empty, fmt.Errorf("%w: expectedVersion and all Shared permission lists are required", domain.ErrBadRequest)
	}
	profile, current, err := d.sharedProfile()
	if err != nil {
		return empty, err
	}
	if req.ExpectedVersion != current.Version {
		return empty, errSharedConflict
	}
	if err := validateSharedChanges(current, req); err != nil {
		return empty, err
	}
	if slices.Equal(current.Allow, req.Allow) && slices.Equal(current.Ask, req.Ask) && slices.Equal(current.Deny, req.Deny) {
		return current, nil
	}

	g := &profile.Settings.Grants
	g.Allow, g.Ask, g.Deny = req.Allow, req.Ask, req.Deny
	data, err := json.Marshal(profile, jsontext.WithIndent("  "))
	if err != nil || len(data) >= maxSharedConfigBytes {
		return empty, errSharedWrite
	}
	data = append(data, '\n')
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	dir, err := d.sharedDir(true)
	if err != nil {
		return empty, err
	}
	defer func() { _ = unix.Close(dir) }()
	if err := writeSharedConfig(ctx, dir, current.Version, data); err != nil {
		return empty, err
	}
	return profile.state(data), nil
}

func validateSharedChanges(old domain.AgySharedPermissions, req domain.UpdateAgySharedPermissionsRequest) error {
	// Unrecognized or duplicate rules from another agy version can remain in
	// place. Reject new duplicates even if they conflict across lists.
	count := make(map[string]int)
	for _, rules := range [][]string{req.Allow, req.Ask, req.Deny} {
		for _, rule := range rules {
			count[rule]++
		}
	}
	for _, pair := range [][2][]string{{old.Allow, req.Allow}, {old.Ask, req.Ask}, {old.Deny, req.Deny}} {
		remaining := make(map[string]int)
		for _, rule := range pair[0] {
			remaining[rule]++
		}
		for _, rule := range pair[1] {
			remaining[rule]--
			if remaining[rule] >= 0 {
				continue
			}
			if count[rule] > 1 {
				return fmt.Errorf("%w: duplicate Shared permission", domain.ErrBadRequest)
			}
			if !validSharedRule(rule) {
				return fmt.Errorf("%w: invalid Shared permission", domain.ErrBadRequest)
			}
		}
	}
	return nil
}

func validSharedRule(rule string) bool {
	action, rest, ok := strings.Cut(rule, "(")
	if !ok || !strings.HasSuffix(rest, ")") || strings.IndexFunc(rule, unicode.IsControl) >= 0 {
		return false
	}
	target := strings.TrimSuffix(rest, ")")
	if target == "" || strings.TrimSpace(target) != target {
		return false
	}
	switch action {
	case "command", "unsandboxed":
		if expr, ok := strings.CutPrefix(target, "regex:"); ok {
			_, err := regexp.Compile(expr)
			return expr != "" && err == nil
		}
		return true
	case "read_file", "write_file", "read_url", "execute_url", "mcp":
		return true
	}
	return false
}

func writeSharedConfig(ctx context.Context, dir int, version string, data []byte) error {
	tmp := ".zavod-" + uuid.NewString() + ".tmp"
	fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return errSharedWrite
	}
	defer func() { _ = unix.Unlinkat(dir, tmp, 0) }()
	file := os.NewFile(uintptr(fd), tmp)
	if _, err := file.Write(data); err != nil || file.Sync() != nil {
		_ = file.Close()
		return errSharedWrite
	}
	if err := file.Close(); err != nil {
		return errSharedWrite
	}

	// Lock the stable directory, since rename replaces the file inode. This
	// serializes Zavod writers across processes. Re-read just before renaming
	// to detect changes from editors that do not participate in the lock.
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errSharedConflict
		}
		return errSharedWrite
	}
	latest, err := readSharedConfig(dir, true)
	if err != nil {
		return err
	}
	if sharedVersion(latest) != version {
		return errSharedConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Renameat(dir, tmp, dir, sharedConfigName); err != nil {
		return errSharedWrite
	}
	_ = unix.Fsync(dir)
	return nil
}
