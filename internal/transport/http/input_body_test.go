package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestInputBodyLimit(t *testing.T) {
	const limit = 512
	const text = "Hi <世界>\n"
	const escaped = `"Hi \u003c\u4e16\u754c\u003e\n"`
	for _, operation := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/input", `{"mode":"queue","text":` + escaped + `,"attachments":[{"id":"picture","name":"pic.png","relativePath":"uploads/pic.png","sizeBytes":64,"mimeType":"image/png","createdAt":"2026-12-01T10:00:00Z"}]}`},
		{http.MethodPost, "/steer", `{"expectedTurnId":"turn-1","text":` + escaped + `,"attachments":[{"id":"picture","name":"pic.png","relativePath":"uploads/pic.png","sizeBytes":64,"mimeType":"image/png","createdAt":"2026-12-01T10:00:00Z"}]}`},
		{http.MethodPatch, "/queue/message", `{"text":` + escaped + `}`},
		{http.MethodPatch, "/queue/message/versions/1", `{"text":` + escaped + `}`},
	} {
		atLimit := operation.body + strings.Repeat(" ", limit-len(operation.body))
		longText := strings.Replace(operation.body, escaped, `"`+strings.Repeat("a", limit+50)+`"`, 1)
		for _, tc := range []struct {
			name, body string
			knownSize  bool
			wantStatus int
			wantRead   int
		}{
			{"known at limit", atLimit, true, http.StatusOK, limit},
			{"stream at limit", atLimit, false, http.StatusOK, limit},
			{"known over limit", atLimit + " ", true, http.StatusRequestEntityTooLarge, 0},
			{"stream over limit in JSON", longText, false, http.StatusRequestEntityTooLarge, limit + 1},
			{"stream over limit after JSON", atLimit + "  ", false, http.StatusRequestEntityTooLarge, limit + 1},
			{"malformed JSON", `{"text": `, false, http.StatusBadRequest, len(`{"text": `)},
		} {
			for _, nodeID := range []string{"local", "remote"} {
				t.Run(operation.method+"/"+nodeID+"/"+tc.name, func(t *testing.T) {
					local := &inputTestEngine{}
					remote := &inputTestPeer{engine: &inputTestEngine{}}
					router := inputTestRouter(t, local, remote, limit)

					body := &countedInputBody{Reader: strings.NewReader(tc.body)}
					req := httptest.NewRequest(operation.method, "/api/nodes/"+nodeID+"/sessions/session"+operation.path, body)
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Idempotency-Key", "input-command")
					if tc.knownSize {
						req.ContentLength = int64(len(tc.body))
					} else if req.ContentLength != -1 {
						t.Fatalf("expected unknown Content-Length, got %d", req.ContentLength)
					}
					w := httptest.NewRecorder()
					router.ServeHTTP(w, req)
					if w.Code != tc.wantStatus || body.read != tc.wantRead {
						t.Fatalf("status=%d, bytes read=%d; want %d and %d; response=%s", w.Code, body.read, tc.wantStatus, tc.wantRead, w.Body)
					}

					if tc.wantStatus != http.StatusOK {
						wantCode := api.ErrorCodeBadRequest
						if tc.wantStatus == http.StatusRequestEntityTooLarge {
							wantCode = api.ErrorCodePayloadTooLarge
						}
						var response api.ErrorResponse
						if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil ||
							w.Header().Get("Content-Type") != "application/json" || response.Code != wantCode || response.Message == "" {
							t.Fatalf("expected structured %q error, got %s (%v)", wantCode, w.Body, err)
						}
						if local.calls != 0 || remote.engine.calls != 0 {
							t.Fatalf("rejected input reached downstream handlers: local=%d, remote=%d", local.calls, remote.engine.calls)
						}
						return
					}

					engine, other := local, remote.engine
					if nodeID == "remote" {
						engine, other = remote.engine, local
						if remote.nodeID != nodeID {
							t.Fatalf("remote target=%q, want %q", remote.nodeID, nodeID)
						}
					}
					if engine.calls != 1 || other.calls != 0 {
						t.Fatalf("input reached wrong handlers: local=%d, remote=%d", local.calls, remote.engine.calls)
					}
					switch operation.path {
					case "/input":
						cmd := engine.submitted
						if cmd.Text != text || cmd.CommandID != "input-command" || cmd.SessionID != "session" || cmd.Mode != domain.InputModeQueue ||
							len(cmd.Attachments) != 1 || cmd.Attachments[0].ID != "picture" || cmd.Attachments[0].RelativePath != "uploads/pic.png" {
							t.Fatalf("unexpected submitted input: %+v", cmd)
						}
					case "/steer":
						cmd := engine.steered
						if cmd.TextValue() != text || cmd.CommandID != "input-command" || cmd.SessionID != "session" || cmd.ExpectedTurnID != "turn-1" ||
							len(cmd.Attachments) != 1 || cmd.Attachments[0].ID != "picture" || cmd.Attachments[0].RelativePath != "uploads/pic.png" {
							t.Fatalf("unexpected steered input: %+v", cmd)
						}
					default:
						if engine.updated.Text != text || engine.updated.ID != "message" || engine.updated.SessionID != "session" {
							t.Fatalf("unexpected queue update: %+v", engine.updated)
						}
					}
				})
			}
		}
	}
}

func TestInputBodyLimitLeavesListAndUploadRoutesAvailable(t *testing.T) {
	const limit = 64
	engine := &inputTestEngine{}
	router := inputTestRouter(t, engine, nil, limit)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list nodes: status=%d, body=%s", w.Code, w.Body)
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("note\n", limit)
	if _, err := io.WriteString(part, content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/local/sessions/session/uploads", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated || engine.upload != content {
		t.Fatalf("upload: status=%d, body=%s, saved bytes=%d", w.Code, w.Body, len(engine.upload))
	}
}

func inputTestRouter(t *testing.T, engine *inputTestEngine, peers PeerRouter, limit int64) http.Handler {
	t.Helper()
	srv, err := NewServer(ServerConfig{Engine: engine, Peers: peers})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	mountOpenAPI(router, srv, limit)
	return router
}

type countedInputBody struct {
	io.Reader
	read int
}

func (b *countedInputBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

type inputTestEngine struct {
	domain.EngineService
	calls     int
	submitted domain.SubmitInputCmd
	steered   domain.SteerSessionCmd
	updated   domain.QueuedMessage
	upload    string
}

func (*inputTestEngine) NodeActivity(context.Context) (domain.NodeActivity, error) {
	return domain.NodeActivity{}, nil
}

func (e *inputTestEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	return domain.NodeInfo{NodeID: "engine"}, nil
}

func (e *inputTestEngine) SubmitInput(_ context.Context, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	e.calls++
	e.submitted = cmd
	return domain.SubmitInputResult{CommandID: cmd.CommandID, Mode: cmd.Mode, Accepted: true}, nil
}

func (e *inputTestEngine) SteerSession(_ context.Context, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	e.calls++
	e.steered = cmd
	return domain.SubmitInputResult{CommandID: cmd.CommandID, Mode: domain.InputModeSteer, Accepted: true}, nil
}

func (e *inputTestEngine) UpdateQueuedMessage(_ context.Context, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	e.calls++
	e.updated = domain.QueuedMessage{ID: msgID, SessionID: sessionID, Text: text}
	return e.updated, nil
}

func (e *inputTestEngine) UpdateQueuedMessageVersion(_ context.Context, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error) {
	e.calls++
	e.updated = domain.QueuedMessage{ID: msgID, SessionID: sessionID, Version: expectedVersion + 1, Text: text}
	return e.updated, nil
}

func (e *inputTestEngine) SaveUpload(_ context.Context, _, filename, mimeType string, r io.Reader) (domain.AttachmentRef, error) {
	data, err := io.ReadAll(r)
	e.upload = string(data)
	return domain.AttachmentRef{ID: "upload", Name: filename, MimeType: mimeType, SizeBytes: int64(len(data))}, err
}

type inputTestPeer struct {
	PeerRouter
	engine *inputTestEngine
	nodeID string
}

func (p *inputTestPeer) SubmitInput(ctx context.Context, nodeID string, cmd domain.SubmitInputCmd) (domain.SubmitInputResult, error) {
	p.nodeID = nodeID
	return p.engine.SubmitInput(ctx, cmd)
}

func (p *inputTestPeer) SteerSession(ctx context.Context, nodeID string, cmd domain.SteerSessionCmd) (domain.SubmitInputResult, error) {
	p.nodeID = nodeID
	return p.engine.SteerSession(ctx, cmd)
}

func (p *inputTestPeer) UpdateQueuedMessage(ctx context.Context, nodeID, sessionID, msgID, text string) (domain.QueuedMessage, error) {
	p.nodeID = nodeID
	return p.engine.UpdateQueuedMessage(ctx, sessionID, msgID, text)
}

func (p *inputTestPeer) UpdateQueuedMessageVersion(ctx context.Context, nodeID, sessionID, msgID string, expectedVersion int64, text string) (domain.QueuedMessage, error) {
	p.nodeID = nodeID
	return p.engine.UpdateQueuedMessageVersion(ctx, sessionID, msgID, expectedVersion, text)
}
