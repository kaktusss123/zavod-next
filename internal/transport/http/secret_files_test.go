package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestHTTPSecretFiles_CreateListUpdateDeleteAndNoValueLeak(t *testing.T) {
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
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex", Title: "HTTP Secrets"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	postCommand := func(cmdID string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(payload)
		url := "/api/nodes/" + meta.NodeID + "/commands/" + meta.NodeEpoch + "/" + cmdID
		req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	secretID := uuid.NewString()
	secretVal := "HTTP_SECRET_BYTES_MUST_NEVER_ECHO_42"
	createRec := postCommand(uuid.NewString(), map[string]any{
		"operation": "create_secret_file",
		"sessionId": sess.Session.ID,
		"body": map[string]any{
			"secretId":         secretID,
			"name":             "my-api-key",
			"value":            secretVal,
			"keepUntilDeleted": false,
		},
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), secretVal) {
		t.Fatalf("create receipt leaked secret value: %s", createRec.Body.String())
	}

	// List secret metadata via GET /secrets.
	listReq := httptest.NewRequest(http.MethodGet, "/api/nodes/"+meta.NodeID+"/sessions/"+sess.Session.ID+"/secrets", nil)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), secretVal) || strings.Contains(listRec.Body.String(), "secret-files") {
		t.Fatalf("list response leaked secret bytes or path: %s", listRec.Body.String())
	}
	var listResp struct {
		Items []struct {
			ID               string  `json:"id"`
			Name             string  `json:"name"`
			KeepUntilDeleted bool    `json:"keepUntilDeleted"`
			ExpiresAt        *string `json:"expiresAt"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].ID != secretID || listResp.Items[0].Name != "my-api-key" || listResp.Items[0].KeepUntilDeleted || listResp.Items[0].ExpiresAt == nil {
		t.Fatalf("unexpected list response: %+v", listResp.Items)
	}

	// Update retention -> keepUntilDeleted = true.
	updRec := postCommand(uuid.NewString(), map[string]any{
		"operation": "update_secret_file",
		"sessionId": sess.Session.ID,
		"body": map[string]any{
			"secretId":         secretID,
			"keepUntilDeleted": true,
		},
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updRec.Code, updRec.Body.String())
	}

	// Delete secret file.
	delRec := postCommand(uuid.NewString(), map[string]any{
		"operation": "delete_secret_file",
		"sessionId": sess.Session.ID,
		"body": map[string]any{
			"secretId": secretID,
		},
	})
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", delRec.Code, delRec.Body.String())
	}

	listRec2 := httptest.NewRecorder()
	router.ServeHTTP(listRec2, httptest.NewRequest(http.MethodGet, "/api/nodes/"+meta.NodeID+"/sessions/"+sess.Session.ID+"/secrets", nil))
	if listRec2.Code != http.StatusOK {
		t.Fatalf("list2 status = %d", listRec2.Code)
	}
	if err := json.Unmarshal(listRec2.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list2: %v", err)
	}
	if len(listResp.Items) != 0 {
		t.Fatalf("list after delete = %+v, want empty", listResp.Items)
	}
}
