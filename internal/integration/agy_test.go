package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/transport"
)

func TestListNodesIncludesHarnessesWhenCLIsAreUnavailable(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry(codex.Config{Models: codex.DefaultModels()}, agy.Config{
		BinaryPath: filepath.Join(dir, "missing-agy"),
	}, pi.Config{BinaryPath: filepath.Join(dir, "missing-pi")})
	drivers := make(map[string]domain.HarnessDriver)
	for _, name := range reg.Names() {
		drv, err := reg.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		drivers[name] = drv
	}
	eng, err := engine.New(engine.Config{NodeName: "mixed", NodeRole: domain.NodeRoleLocal, Store: st, Drivers: drivers})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	srv, err := transport.NewServer(transport.Config{Engine: eng, AuthStore: st})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	httpServer := httptest.NewServer(srv)
	defer httpServer.Close()

	status, raw := httpJSON(t, http.MethodGet, httpServer.URL+"/api/nodes", "", nil)
	var nodes api.ListNodesResponse
	if err := json.Unmarshal(raw, &nodes); err != nil || status != http.StatusOK || len(nodes.Nodes) != 1 {
		t.Fatalf("GET /api/nodes status=%d body=%s err=%v", status, raw, err)
	}
	caps := nodes.Nodes[0].Capabilities
	if len(caps) != 3 || caps[0].Harness != "agy" || caps[1].Harness != "codex" || caps[2].Harness != "pi" ||
		len(caps[0].Models) != 0 || !caps[0].SupportsNativeResume || len(caps[1].Models) == 0 ||
		len(caps[2].Models) != 0 || !caps[2].SupportsNativeResume || caps[2].SupportsSubagents {
		t.Fatalf("unexpected capabilities %+v", caps)
	}
}
