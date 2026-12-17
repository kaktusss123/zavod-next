package httpapi

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHandleGetSessionUploadContent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"), store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir, workspace.WithClock(func() time.Time { return now }))
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	srv, err := NewServer(ServerConfig{Engine: eng})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)

	ctx := context.Background()
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "Upload Preview"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Minimal valid 1x1 PNG header bytes sniffed as image/png by http.DetectContentType.
	pngBytes := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)

	pngAtt, err := eng.SaveUpload(ctx, sess.Session.ID, "shot.png", "image/png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("SaveUpload png: %v", err)
	}
	svgAtt, err := eng.SaveUpload(ctx, sess.Session.ID, "bad.svg", "image/svg+xml", bytes.NewReader(svgBytes))
	if err != nil {
		t.Fatalf("SaveUpload svg: %v", err)
	}

	t.Run("serves safe raster image inline with nosniff and sandbox csp", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+pngAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "sandbox" {
			t.Fatalf("CSP = %q, want sandbox", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
			t.Fatalf("body mismatch")
		}
	})

	t.Run("forces non-raster SVG to application/octet-stream attachment", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+svgAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("Content-Type = %q, want application/octet-stream", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), svgBytes) {
			t.Fatalf("body mismatch")
		}
	})

	t.Run("returns 404 when upload is missing", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/00000000-0000-4000-8000-000000000000/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d (%s), want 404", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects same-length tampered upload with 403 before sending body", func(t *testing.T) {
		tampered := append([]byte(nil), pngBytes...)
		tampered[len(tampered)-1] ^= 0xff
		uploadPath := filepath.Join(sess.Session.WorkspaceDir, filepath.FromSlash(pngAtt.RelativePath))
		if err := os.WriteFile(uploadPath, tampered, 0o600); err != nil {
			t.Fatalf("overwrite upload file: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/local/sessions/"+sess.Session.ID+"/uploads/"+pngAtt.ID+"/content", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d (%s), want 403 Forbidden for tampered upload", rec.Code, rec.Body.String())
		}
	})
}

type abortingUploadPeerRouter struct {
	PeerRouter
	onUpload func(ctx context.Context, content io.Reader) error
}

func (a *abortingUploadPeerRouter) SaveUpload(ctx context.Context, _, _, _, _ string, content io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, a.onUpload(ctx, content)
}

func (a *abortingUploadPeerRouter) PutUpload(ctx context.Context, _, _, _, _, _ string, content io.Reader) (domain.AttachmentRef, error) {
	return domain.AttachmentRef{}, a.onUpload(ctx, content)
}

func (a *abortingUploadPeerRouter) AcceptCommand(context.Context, domain.IntakeSubmission) (domain.IntakeReceipt, error) {
	return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
}

func (a *abortingUploadPeerRouter) GetCommandReceipt(context.Context, domain.IntakeAddress) (domain.IntakeReceipt, error) {
	return domain.IntakeReceipt{}, domain.ErrUnsupportedCapability
}

func (a *abortingUploadPeerRouter) AcceptCommandUpload(ctx context.Context, _ domain.IntakeUploadRequest, content io.Reader) (domain.IntakeReceipt, error) {
	return domain.IntakeReceipt{}, a.onUpload(ctx, content)
}

func TestMultipartUploadAbortReadWakesBlockedHTTPBody(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	cases := []struct {
		name   string
		method string
		path   string
	}{
		{
			name:   "post_upload",
			method: http.MethodPost,
			path:   "/api/nodes/remote-node/sessions/sess-1/uploads",
		},
		{
			name:   "put_upload",
			method: http.MethodPut,
			path:   "/api/nodes/remote-node/sessions/sess-1/uploads/" + uuid.NewString(),
		},
		{
			name:   "intake_command_upload",
			method: http.MethodPut,
			path:   "/api/nodes/remote-node/commands/epoch-1/" + uuid.NewString() + "/uploads/sess-1/" + uuid.NewString(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			readErrCh := make(chan error, 1)
			peers := &abortingUploadPeerRouter{
				onUpload: func(_ context.Context, content io.Reader) error {
					aborter, ok := content.(interface{ AbortRead(error) })
					if !ok {
						t.Errorf("upload reader %T does not implement AbortRead(error)", content)
						return domain.ErrPeerUncertain
					}
					// Consume the full initial chunk so the next Read blocks on the stalled HTTP body.
					if _, err := io.ReadFull(content, make([]byte, 4096)); err != nil {
						t.Errorf("initial read failed: %v", err)
						return err
					}
					go func() {
						time.Sleep(30 * time.Millisecond)
						aborter.AbortRead(domain.ErrPeerUncertain)
					}()
					buf := make([]byte, 4096)
					_, rErr := content.Read(buf)
					readErrCh <- rErr
					return domain.ErrPeerUncertain
				},
			}

			srv, err := NewServer(ServerConfig{Engine: eng, Peers: peers})
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			router := chi.NewRouter()
			MountOpenAPI(router, srv)

			handlerDone := make(chan struct{}, 1)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { handlerDone <- struct{}{} }()
				router.ServeHTTP(w, r)
			}))
			defer ts.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			writerDone := make(chan struct{})
			go func() {
				defer close(writerDone)
				part, pErr := mw.CreateFormFile("file", "stalled.bin")
				if pErr == nil {
					_, _ = part.Write(bytes.Repeat([]byte("x"), 4096))
				}
				<-ctx.Done()
				_ = pw.Close()
			}()
			defer func() {
				cancel()
				_ = pw.Close()
				<-writerDone
			}()

			req, err := http.NewRequestWithContext(ctx, tc.method, ts.URL+tc.path, pr)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", mw.FormDataContentType())

			respCh := make(chan *http.Response, 1)
			go func() {
				resp, _ := ts.Client().Do(req)
				respCh <- resp
			}()

			select {
			case rErr := <-readErrCh:
				if rErr == nil {
					t.Fatal("expected aborted HTTP body read to return an error")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("blocked HTTP body read did not wake after AbortRead")
			}

			select {
			case <-handlerDone:
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP upload handler did not exit promptly after AbortRead")
			}

			select {
			case resp := <-respCh:
				if resp != nil {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusBadGateway {
						t.Fatalf("status = %d, want 502", resp.StatusCode)
					}
				}
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP client did not finish after handler returned")
			}
		})
	}
}

func TestLateAbortReadAfterHandlerReturnDoesNotPoisonKeepAliveConnection(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	st, err := store.OpenSeeded(context.Background(), filepath.Join(dataDir, "zavod.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ins := workspace.New(dataDir)
	eng, err := engine.New(engine.Config{Store: st, Workspace: ins})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	aborterCh := make(chan interface{ AbortRead(error) }, 1)
	peers := &abortingUploadPeerRouter{
		onUpload: func(_ context.Context, content io.Reader) error {
			if aborter, ok := content.(interface{ AbortRead(error) }); ok {
				aborterCh <- aborter
			}
			_, _ = io.Copy(io.Discard, content)
			return domain.ErrConflict
		},
	}

	srv, err := NewServer(ServerConfig{Engine: eng, Peers: peers})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	router := chi.NewRouter()
	MountOpenAPI(router, srv)
	ts := httptest.NewServer(router)
	defer ts.Close()

	// Send first upload that fails normally (409) and returns while keeping the connection alive.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("hello"))
	_ = mw.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, ts.URL+"/api/nodes/remote-node/sessions/sess-1/uploads/"+uuid.NewString(), &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := ts.Client()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("first upload Do: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("first upload status = %d, want 409", resp.StatusCode)
	}

	// Trigger a late AbortRead AFTER the handler has already returned.
	select {
	case aborter := <-aborterCh:
		aborter.AbortRead(domain.ErrPeerUncertain)
	default:
		t.Fatal("expected captured AbortRead handle")
	}

	// Next request reusing the same keep-alive HTTP client must actually reuse the TCP connection
	// (proving late AbortRead did not expire the underlying net.Conn deadline).
	var reusedConn bool
	traceCtx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			reusedConn = info.Reused
		},
	})
	req2, err := http.NewRequestWithContext(traceCtx, http.MethodGet, ts.URL+"/api/nodes/local/known-projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("follow-up keep-alive request failed after late AbortRead: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("follow-up keep-alive status = %d, want 200", resp2.StatusCode)
	}
	if !reusedConn {
		t.Fatal("expected follow-up request to reuse the existing keep-alive TCP connection")
	}
}
