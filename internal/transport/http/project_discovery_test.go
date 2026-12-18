package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHTTPProjectCatalogAndDirectoryListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	repos := filepath.Join(home, "repos")
	recentRepo := filepath.Join(repos, "zavod-next")
	siblingRepo := filepath.Join(repos, "agent-kit")
	secretDir := filepath.Join(base, "secret-files")

	for _, dir := range []string{
		filepath.Join(recentRepo, ".git"),
		filepath.Join(siblingRepo, ".git"),
		secretDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.OpenSeeded(ctx, filepath.Join(base, "zavod.db"))
	if err != nil {
		t.Fatalf("store.OpenSeeded: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(base, workspace.WithHomeDir(home), workspace.WithSecretFilesDir(secretDir))
	eng, err := engine.New(engine.Config{
		Store:     st,
		Workspace: ins,
		NodeName:  "local-mac",
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	if _, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		Title:        "Seed",
		Harness:      "codex",
		ProjectPaths: []string{recentRepo},
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	r := chi.NewRouter()
	MountOpenAPI(r, srv)
	ts := httptest.NewServer(r)
	defer ts.Close()

	// 1. /api/nodes advertises supportsProjectDiscovery: true
	resp, err := http.Get(ts.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes status = %d", resp.StatusCode)
	}
	var nodesResp api.ListNodesResponse
	if err := json.NewDecoder(resp.Body).Decode(&nodesResp); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodesResp.Nodes) != 1 || nodesResp.Nodes[0].SupportsProjectDiscovery == nil || !*nodesResp.Nodes[0].SupportsProjectDiscovery {
		t.Fatalf("Nodes = %+v, want SupportsProjectDiscovery=true", nodesResp.Nodes)
	}
	localID := nodesResp.LocalNodeId

	// 2. /api/nodes/{id}/project-catalog returns recent + sibling discovered + roots
	catResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/project-catalog")
	if err != nil {
		t.Fatalf("GET project-catalog: %v", err)
	}
	defer func() { _ = catResp.Body.Close() }()
	if catResp.StatusCode != http.StatusOK {
		t.Fatalf("GET project-catalog status = %d", catResp.StatusCode)
	}
	var catalog api.ProjectCatalogResponse
	if err := json.NewDecoder(catResp.Body).Decode(&catalog); err != nil {
		t.Fatalf("decode project-catalog: %v", err)
	}
	if len(catalog.Recent) != 1 || catalog.Recent[0].Name != "zavod-next" || catalog.Recent[0].Kind != api.ProjectKindRepo {
		t.Fatalf("catalog.Recent = %+v", catalog.Recent)
	}
	if len(catalog.Discovered) != 1 || catalog.Discovered[0].Name != "agent-kit" {
		t.Fatalf("catalog.Discovered = %+v", catalog.Discovered)
	}

	// 3. /api/nodes/{id}/fs/dirs lists subdirectories and enforces 400/403/404 status codes
	dirResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/fs/dirs?path=" + url.QueryEscape("~/repos/"))
	if err != nil {
		t.Fatalf("GET fs/dirs: %v", err)
	}
	defer func() { _ = dirResp.Body.Close() }()
	if dirResp.StatusCode != http.StatusOK {
		t.Fatalf("GET fs/dirs status = %d", dirResp.StatusCode)
	}
	var listing api.DirectoryListingResponse
	if err := json.NewDecoder(dirResp.Body).Decode(&listing); err != nil {
		t.Fatalf("decode fs/dirs: %v", err)
	}
	if len(listing.Entries) != 2 || listing.Entries[0].Name != "agent-kit" || listing.Entries[1].Name != "zavod-next" {
		t.Fatalf("listing.Entries = %+v", listing.Entries)
	}

	for _, tc := range []struct {
		rawPath    string
		wantStatus int
	}{
		{"/tmp/../etc", http.StatusBadRequest},
		{secretDir, http.StatusForbidden},
		{filepath.Join(home, "no-such-dir"), http.StatusNotFound},
	} {
		errResp, err := http.Get(ts.URL + "/api/nodes/" + localID + "/fs/dirs?path=" + url.QueryEscape(tc.rawPath))
		if err != nil {
			t.Fatalf("GET fs/dirs(%q): %v", tc.rawPath, err)
		}
		_ = errResp.Body.Close()
		if errResp.StatusCode != tc.wantStatus {
			t.Fatalf("GET fs/dirs(%q) status = %d, want %d", tc.rawPath, errResp.StatusCode, tc.wantStatus)
		}
	}

	// 4. POST /api/nodes/{id}/projects/clone clones a repo over HTTP and enforces 400/403/409
	workSrc := filepath.Join(base, "clone-src")
	if err := os.MkdirAll(workSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit(workSrc, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(workSrc, "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(workSrc, "add", "hello.txt")
	runGit(workSrc, "commit", "-m", "init")
	httpGitRoot := filepath.Join(base, "git-http")
	if err := os.MkdirAll(httpGitRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	bareRepo := filepath.Join(httpGitRoot, "cloned-app.git")
	runGit(httpGitRoot, "clone", "--bare", workSrc, bareRepo)
	runGit(bareRepo, "update-server-info")
	gitServer := httptest.NewServer(http.FileServer(http.Dir(httpGitRoot)))
	defer gitServer.Close()

	postClone := func(body any) *http.Response {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.Post(ts.URL+"/api/nodes/"+localID+"/projects/clone", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("POST clone: %v", err)
		}
		return res
	}

	cloneRes := postClone(map[string]string{
		"url":       gitServer.URL + "/cloned-app.git",
		"targetDir": "~/repos",
	})
	defer func() { _ = cloneRes.Body.Close() }()
	if cloneRes.StatusCode != http.StatusOK {
		t.Fatalf("POST clone status = %d, want 200", cloneRes.StatusCode)
	}
	var cloned api.CloneProjectResponse
	if err := json.NewDecoder(cloneRes.Body).Decode(&cloned); err != nil {
		t.Fatalf("decode clone response: %v", err)
	}
	if cloned.Project.Name != "cloned-app" || cloned.Project.Kind != api.ProjectKindRepo || !cloned.Project.Exists {
		t.Fatalf("unexpected cloned project: %+v", cloned.Project)
	}

	dupRes := postClone(map[string]string{
		"url":       gitServer.URL + "/cloned-app.git",
		"targetDir": "~/repos",
	})
	_ = dupRes.Body.Close()
	if dupRes.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate clone status = %d, want 409", dupRes.StatusCode)
	}

	badRes := postClone(map[string]string{
		"url": "file:///etc/passwd",
	})
	_ = badRes.Body.Close()
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("file:// clone status = %d, want 400", badRes.StatusCode)
	}

	forbidRes := postClone(map[string]string{
		"url":       gitServer.URL + "/cloned-app.git",
		"targetDir": secretDir,
	})
	_ = forbidRes.Body.Close()
	if forbidRes.StatusCode != http.StatusForbidden {
		t.Fatalf("secretDir clone status = %d, want 403", forbidRes.StatusCode)
	}

	// 5. Async observable clone jobs (/projects/clones): start (202), list, complete, dismiss (DELETE).
	if nodesResp.Nodes[0].SupportsProjectCloneJobs == nil || !*nodesResp.Nodes[0].SupportsProjectCloneJobs {
		t.Fatalf("Nodes = %+v, want SupportsProjectCloneJobs=true", nodesResp.Nodes)
	}

	startRaw, _ := json.Marshal(map[string]string{
		"url":        gitServer.URL + "/cloned-app.git",
		"targetDir":  "~/repos",
		"folderName": "cloned-app-async",
	})
	startRes, err := http.Post(ts.URL+"/api/nodes/"+localID+"/projects/clones", "application/json", bytes.NewReader(startRaw))
	if err != nil {
		t.Fatalf("POST projects/clones: %v", err)
	}
	defer func() { _ = startRes.Body.Close() }()
	if startRes.StatusCode != http.StatusAccepted {
		t.Fatalf("POST projects/clones status = %d, want 202", startRes.StatusCode)
	}
	var started api.ProjectCloneJobResponse
	if err := json.NewDecoder(startRes.Body).Decode(&started); err != nil {
		t.Fatalf("decode start clone response: %v", err)
	}
	if started.Job.Id == "" || started.Job.FolderName != "cloned-app-async" {
		t.Fatalf("unexpected started job: %+v", started.Job)
	}

	var finishedJob *api.ProjectCloneJob
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		listRes, lErr := http.Get(ts.URL + "/api/nodes/" + localID + "/projects/clones")
		if lErr != nil {
			t.Fatalf("GET projects/clones: %v", lErr)
		}
		var listBody api.ProjectCloneJobsResponse
		dErr := json.NewDecoder(listRes.Body).Decode(&listBody)
		_ = listRes.Body.Close()
		if dErr != nil {
			t.Fatalf("decode list clones: %v", dErr)
		}
		for i := range listBody.Jobs {
			if listBody.Jobs[i].Id == started.Job.Id && listBody.Jobs[i].State == api.ProjectCloneStateCompleted {
				j := listBody.Jobs[i]
				finishedJob = &j
				break
			}
		}
		if finishedJob != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finishedJob == nil || finishedJob.Project == nil || finishedJob.Project.Name != "cloned-app-async" {
		t.Fatalf("expected completed async clone job, got %+v", finishedJob)
	}

	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/nodes/"+localID+"/projects/clones/"+started.Job.Id, nil)
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE projects/clones/{id}: %v", err)
	}
	_ = delRes.Body.Close()
	if delRes.StatusCode != http.StatusOK {
		t.Fatalf("DELETE projects/clones/{id} status = %d, want 200", delRes.StatusCode)
	}

	listAfterRes, err := http.Get(ts.URL + "/api/nodes/" + localID + "/projects/clones")
	if err != nil {
		t.Fatalf("GET projects/clones after delete: %v", err)
	}
	defer func() { _ = listAfterRes.Body.Close() }()
	var listAfter api.ProjectCloneJobsResponse
	if err := json.NewDecoder(listAfterRes.Body).Decode(&listAfter); err != nil {
		t.Fatalf("decode list after delete: %v", err)
	}
	if len(listAfter.Jobs) != 0 {
		t.Fatalf("jobs after dismiss = %+v, want empty", listAfter.Jobs)
	}
}
