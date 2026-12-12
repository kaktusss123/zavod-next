package integration_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

// Run explicitly with a real CLI, isolated profile and loopback Responses
// endpoint. Keep one turn in flight across a second thread's stop and resume.
func TestRealCodexSharedServer(t *testing.T) {
	if os.Getenv("ZAVOD_TEST_SHARED_CODEX") != "1" {
		t.Skip("requires a local Codex CLI with thread/unsubscribe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	held := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	started := sync.OnceFunc(func() { close(held) })
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/responses" {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		label := "answer-B"
		if strings.Contains(string(body), "revoked-input") {
			t.Error("revoked frame reached the model")
		}
		if strings.Contains(string(body), "hold-thread-A") {
			started()
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			label = "answer-A"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []struct{ kind, fields string }{
			{"response.created", `"response":{"id":"resp_1"}`},
			{"response.output_item.done", `"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"` + label + `"}]}`},
			{"response.completed", `"response":{"id":"resp_1","status":"completed","output":[]}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q,%s}\n\n", event.kind, event.kind, event.fields)
		}
	}))
	defer model.Close()
	defer unblock()
	home := t.TempDir()
	cfg := fmt.Sprintf("model = \"gpt-5.4\"\nmodel_provider = \"fixture\"\n[model_providers.fixture]\nname = \"fixture\"\nbase_url = %q\nwire_api = \"responses\"\n[analytics]\nenabled = false\n", model.URL+"/v1")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	drv := codex.New(codex.Config{ShareAppServer: true, ExtraEnv: map[string]string{
		"HOME": home, "CODEX_HOME": home, "TMPDIR": home, "NO_PROXY": "127.0.0.1",
		"OPENAI_API_KEY": "", "CODEX_API_KEY": "", "OPENAI_BASE_URL": model.URL + "/v1",
	}})
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { unblock(); _ = eng.Shutdown(context.Background()); _ = st.Close() }()
	project := t.TempDir()
	open := func(id string) string {
		t.Helper()
		res, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", CommandID: id, PermissionMode: "on-request", ProjectPaths: []string{project}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Session.ID
	}
	send := func(id, text string) {
		t.Helper()
		res, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{SessionID: id, CommandID: text, Text: text, Mode: domain.InputModeSend})
		if err != nil || res.DeliveryState != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v %v", res, err)
		}
	}
	await := func(id string, status domain.SessionStatus) string {
		t.Helper()
		var saved domain.Session
		waitUntil(t, 10*time.Second, string(status), func() bool {
			var err error
			saved, err = st.GetSession(ctx, id)
			return err == nil && saved.Status == status && saved.NativeSessionID != ""
		})
		return saved.NativeSessionID
	}
	checkShared := func() int {
		t.Helper()
		leases, err := st.ListStaleLeases(ctx)
		if err != nil || len(leases) != 2 || leases[0].PID <= 0 || leases[0].PID != leases[1].PID || leases[0].SessionID == leases[1].SessionID {
			t.Fatalf("expected two owners of one process: %+v %v", leases, err)
		}
		return leases[0].PID
	}
	a, b := open("create-a"), open("create-b")
	send(a, "hold-thread-A")
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	send(b, "thread-B")
	nativeB := await(b, domain.SessionStatusIdle)
	nativeA := await(a, domain.SessionStatusRunning)
	if nativeA == nativeB {
		t.Fatal("shared native identity")
	}
	pid := checkShared()
	// Interrupt a third session in the middle of a large UTF-8 frame. A
	// partial request must neither reach the model nor kill A and B.
	projects, err := st.ListProjects(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	third, err := drv.Start(ctx, domain.LaunchSpec{SessionID: "partial", LaunchAttemptID: 1, WorkspaceDir: t.TempDir(), Projects: projects, PermissionMode: "on-request"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close(ctx) }()
	if third.PID() != pid {
		t.Fatal("partial write used separate process")
	}
	wrote := false
	out := third.SendInput(ctx, domain.TurnInput{TurnID: "cancel", Text: "revoked-input" + strings.Repeat("界", 30000)}, domain.DeliveryGuard{
		OnWriteStart: func() { wrote = true },
		WithWriteAttempt: func(write func()) error {
			if wrote {
				return domain.ErrLaunchSuperseded
			}
			write()
			return nil
		},
	})
	if !wrote || out.State != domain.DeliveryStateNotSent || !errors.Is(out.Err, domain.ErrLaunchSuperseded) {
		t.Fatalf("partial write: %+v", out)
	}
	if err = third.Close(ctx); err != nil {
		t.Fatal(err)
	}

	if err := eng.StopSession(ctx, b); err != nil {
		t.Fatal(err)
	}
	await(b, domain.SessionStatusInterrupted)
	if err := eng.RestartSession(ctx, b); err != nil {
		t.Fatal(err)
	}
	if await(b, domain.SessionStatusIdle) != nativeB || checkShared() != pid {
		t.Fatal("wrong resume target")
	}
	send(b, "thread-B-again")
	await(b, domain.SessionStatusIdle)
	unblock()
	await(a, domain.SessionStatusIdle)
	for id, label := range map[string]string{a: "answer-A", b: "answer-B"} {
		snap, err := st.ReadSessionSnapshot(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, ev := range snap.Events {
			if ev.Kind != domain.StreamEventKindMessage {
				continue
			}
			text := string(ev.PayloadJSON)
			if strings.Contains(text, "answer-") && !strings.Contains(text, label) {
				t.Fatalf("cross-thread message: %s", text)
			}
			found = found || strings.Contains(text, label)
		}
		if !found {
			t.Fatalf("missing response %s", label)
		}
	}
}
