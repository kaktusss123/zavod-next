package workspace_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestPlaybookInbox(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ins := workspace.New(t.TempDir())
	project := domain.ProjectRef{CanonicalPath: dir, BindingID: "project"}
	path := filepath.Join(dir, "zavod-inbox.json")
	const item = `{"id":"A","version":"1","title":"Title","body":"Details"}`
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(valid bool, n int) {
		t.Helper()
		got, err := ins.ReadInbox(t.Context(), project)
		if valid != (err == nil) || len(got) != n {
			t.Fatalf("got %d rows, err %v, want valid=%v and %d rows", len(got), err, valid, n)
		}
	}
	check(false, 0)
	write("[]")
	check(true, 0)
	write("[" + item + "," + item + "]")
	check(true, 2)
	for _, bad := range []string{"null", "[] []", "[{}]", "[" + strings.Repeat(item+",", 32) + item + "]", "[" + item + "," + strings.Replace(item, "Details", "Changed", 1) + "]", "[" + strings.Replace(item, `"id"`, `"id":"B","id"`, 1) + "]", strings.Repeat(" ", 65536) + "[]"} {
		write(bad)
		check(false, 0)
	}
	write("[" + item + "]")
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	alt := filepath.Join(dir, "other")
	if err = os.Link(path, alt); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(alt, path); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
}
