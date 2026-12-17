package zavodmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/kaktusss123/zavod-next/internal/atlassian"
	"github.com/kaktusss123/zavod-next/internal/domain"
)

type Bridge struct {
	Path   string
	server *http.Server
}

type request struct {
	SessionDir string          `json:"sessionDir"`
	Query      atlassian.Query `json:"query"`
}

// Listen exposes reads only. Use a short private directory because the node's
// data path can exceed the platform limit for a Unix socket address.
func Listen(service *atlassian.Service, getSession func(context.Context, string) (domain.Session, error)) (*Bridge, error) {
	dir, err := os.MkdirTemp("/tmp", "zavod-mcp-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		valid := func() bool {
			session, err := getSession(ctx, filepath.Base(req.SessionDir))
			return err == nil && filepath.IsAbs(req.SessionDir) && session.WorkspaceDir == req.SessionDir
		}
		if !valid() {
			http.Error(w, "session unavailable", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/products":
			products := make(map[string][]string)
			for _, c := range service.Status().Connections {
				products[c.Product] = c.Scope
			}
			_ = json.NewEncoder(w).Encode(products)
		case "/query":
			res, err := service.Query(ctx, req.Query)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if !valid() {
				http.Error(w, "session unavailable", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(res)
		case "/download-attachment":
			var (
				dl  atlassian.AttachmentDownload
				err error
			)
			switch req.Query.Operation {
			case "", atlassian.JiraAttachment:
				dl, err = service.DownloadJiraAttachment(ctx, req.Query.Key, req.Query.AttachmentID, req.SessionDir)
			case atlassian.ConfluenceAttachment:
				dl, err = service.DownloadConfluenceAttachment(ctx, req.Query.PageID, req.Query.AttachmentID, req.SessionDir)
			default:
				http.Error(w, "unknown attachment operation", http.StatusBadRequest)
				return
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if !valid() {
				_ = os.Remove(dl.Path)
				http.Error(w, "session unavailable", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(dl)
		default:
			http.NotFound(w, r)
		}
	})
	b := &Bridge{Path: path, server: &http.Server{Handler: handler, ReadTimeout: 5 * time.Second, WriteTimeout: 65 * time.Second, IdleTimeout: 10 * time.Second}}
	go func() { _ = b.server.Serve(ln) }()
	return b, nil
}

func (b *Bridge) Close() {
	_ = b.server.Close()
	_ = os.Remove(filepath.Dir(b.Path))
}

type bridgeClient struct {
	sessionDir string
	client     *http.Client
}

func newBridgeClient(sessionDir, socket string) bridgeClient {
	return bridgeClient{sessionDir: sessionDir, client: &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
		Timeout:       65 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c bridgeClient) call(ctx context.Context, path string, q atlassian.Query) ([]byte, error) {
	data, err := json.Marshal(request{SessionDir: c.sessionDir, Query: q})
	if err != nil || len(data) > 32<<10 {
		return nil, errors.New("invalid query or cursor")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://zavod"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, errors.New("local Zavod node unavailable")
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 192<<10))
	if err != nil {
		return nil, errors.New("cannot read Zavod response")
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(string(bytes.TrimSpace(raw)))
	}
	if !json.Valid(raw) {
		return nil, errors.New("invalid Zavod response")
	}
	return raw, nil
}
