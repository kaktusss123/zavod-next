package agy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func testSharedProfile(t *testing.T, content string) (*Driver, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".gemini", "config", "config.json")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return New(Config{}), path
}

func TestAgySharedPreservesProfile(t *testing.T) {
	d, path := testSharedProfile(t, `{
		"other": 123456789012345678901234567890,
		"userSettings": {
			"project": {"nested": [true, "private"]},
			"globalPermissionGrants": {
				"allow": ["future(rule)", "command(ls)"],
				"deny": ["command(ls)"],
				"future": {"value": "preserved"}
			}
		}
	}`)
	before, err := d.GetAgySharedPermissions(t.Context())
	if err != nil || before.Version == "" || before.Ask == nil || len(before.Allow) != 2 || len(before.Deny) != 1 {
		t.Fatalf("read = %+v, %v", before, err)
	}
	req := domain.UpdateAgySharedPermissionsRequest{
		ExpectedVersion: before.Version,
		Allow:           append(before.Allow, "command(git status)"),
		Ask:             []string{"mcp(server/tool)"},
		Deny:            append(before.Deny, "write_file(.env)"),
	}
	updated, err := d.UpdateAgySharedPermissions(t.Context(), req)
	if err != nil || updated.Version == before.Version {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	reread, err := d.GetAgySharedPermissions(t.Context())
	if err != nil || !reflect.DeepEqual(reread, updated) {
		t.Fatalf("reread = %+v, %v", reread, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Other    json.Number `json:"other"`
		Settings struct {
			Project json.RawMessage            `json:"project"`
			Grants  map[string]json.RawMessage `json:"globalPermissionGrants"`
		} `json:"userSettings"`
	}
	if json.Unmarshal(data, &got) != nil || got.Other.String() != "123456789012345678901234567890" ||
		!strings.Contains(string(got.Settings.Project), "private") || !strings.Contains(string(got.Settings.Grants["future"]), "preserved") {
		t.Fatalf("lost unknown fields: %s", data)
	}
	if _, err := d.UpdateAgySharedPermissions(t.Context(), req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale version: %v", err)
	}
	req.ExpectedVersion = updated.Version
	if err := os.WriteFile(path, append(data, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpdateAgySharedPermissions(t.Context(), req); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("external edit: %v", err)
	}
}

func TestAgySharedNewProfileConcurrentUpdate(t *testing.T) {
	d, path := testSharedProfile(t, "")
	before, err := d.GetAgySharedPermissions(t.Context())
	if err != nil || before.Allow == nil || before.Ask == nil || before.Deny == nil {
		t.Fatalf("empty = %+v, %v", before, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("GET should not create directories")
	}
	result := make(chan error, 2)
	for _, rule := range []string{"command(git status)", "read_url(example.com)"} {
		go func() {
			_, err := d.UpdateAgySharedPermissions(t.Context(), domain.UpdateAgySharedPermissionsRequest{
				ExpectedVersion: before.Version, Allow: []string{rule}, Ask: []string{}, Deny: []string{},
			})
			result <- err
		}()
	}
	first, second := <-result, <-result
	if second == nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, domain.ErrConflict) {
		t.Fatalf("concurrent writes = %v, %v", first, second)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("stat = %v, %v", info, err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Fatalf("left temporary files = %v, %v", files, err)
	}
	current, err := d.GetAgySharedPermissions(t.Context())
	if err != nil || len(current.Allow) != 1 {
		t.Fatalf("created = %+v, %v", current, err)
	}
	if state, err := d.UpdateAgySharedPermissions(t.Context(), domain.UpdateAgySharedPermissionsRequest{
		ExpectedVersion: current.Version, Allow: []string{}, Ask: []string{}, Deny: []string{},
	}); err != nil || state.Version == current.Version || len(state.Allow) != 0 {
		t.Fatalf("remove rule = %+v, %v", state, err)
	}
}

func TestAgySharedRejectsInvalidUpdates(t *testing.T) {
	d, path := testSharedProfile(t, "{}")
	initial, err := d.GetAgySharedPermissions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range [][]string{
		nil, {""}, {"raw"}, {"command()"}, {"command (ls)"}, {"unknown(x)"}, {"command(\n)"},
		{"command(regex:[)"}, {"command(git)", "command(git)"}, {"read_url(example.com)"},
	} {
		_, err := d.UpdateAgySharedPermissions(t.Context(), domain.UpdateAgySharedPermissionsRequest{
			ExpectedVersion: initial.Version, Allow: list, Ask: []string{"read_url(example.com)"}, Deny: []string{},
		})
		if !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("invalid %q: %v", list, err)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}" {
		t.Fatalf("profile changed: %s, %v", data, err)
	}
}

func TestAgySharedRefusesUnsafeProfile(t *testing.T) {
	for _, data := range []string{`null`, `{"private":`, `{"private":1,"private":2}`, `{"userSettings":{"globalPermissionGrants":{"allow":{}}}}`,
		`{"userSettings":{"globalPermissionGrants":{"allow":null}}}`, `{"userSettings":{"globalPermissionGrants":{"deny":[null]}}}`, `{"userSettings":null}`} {
		d, _ := testSharedProfile(t, data)
		if _, err := d.GetAgySharedPermissions(t.Context()); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("invalid profile returned %v", err)
		}
	}
	d, path := testSharedProfile(t, "{}")
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	state, err := d.GetAgySharedPermissions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpdateAgySharedPermissions(t.Context(), domain.UpdateAgySharedPermissionsRequest{
		ExpectedVersion: state.Version, Allow: []string{"command(git)"}, Ask: []string{}, Deny: []string{},
	}); err == nil {
		t.Fatal("replaced read-only profile")
	}
	if err := os.Rename(path, path+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".bak", path); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetAgySharedPermissions(t.Context()); err == nil {
		t.Fatal("followed profile symlink")
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{Env: map[string]string{"HOME": t.TempDir()}})
	if _, err := d.GetAgySharedPermissions(t.Context()); !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("custom home: %v", err)
	}
}
