package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const inboxFile = "zavod-inbox.json"

// ReadInbox accepts a single public regular file directly inside the bound
// project. Never use readLocalFile here: it resolves user-selected links.
func (i *Inspector) ReadInbox(ctx context.Context, p domain.ProjectRef) ([]domain.InboxItem, error) {
	const limit = 64 << 10
	dir := p.CanonicalPath
	if dir == "" || p.BindingID == "" || i.isProtectedRootRel(dir, inboxFile) || i.isProtectedSecretPath(filepath.Join(dir, inboxFile)) {
		return nil, domain.ErrForbidden
	}
	root, err := openVerifiedRoot(dir)
	if err != nil {
		return nil, domain.ErrForbidden
	}
	defer func() { _ = root.Close() }()
	before, err := root.Lstat(inboxFile)
	if err != nil || !publicInbox(before) || before.Size() > limit {
		return nil, domain.ErrForbidden
	}
	f, err := root.OpenFile(inboxFile, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, domain.ErrForbidden
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !publicInbox(info) || !os.SameFile(before, info) || info.Size() > limit {
		return nil, domain.ErrForbidden
	}
	data, truncated, err := readBoundedWithContext(ctx, f, limit)
	if err != nil || truncated || !utf8.Valid(data) {
		return nil, domain.ErrBadRequest
	}
	after, err := root.Lstat(inboxFile)
	if err != nil || !publicInbox(after) || !os.SameFile(info, after) || info.Size() != int64(len(data)) || !info.ModTime().Equal(after.ModTime()) {
		return nil, domain.ErrForbidden
	}
	return decodeInbox(data)
}

func publicInbox(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1 && info.Mode().IsRegular() && info.Mode().Perm()&0044 != 0
}

// Read field names explicitly so duplicate keys cannot change the approved
// snapshot when two JSON readers disagree about the winning value.
func decodeInbox(data []byte) ([]domain.InboxItem, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	token := func(want json.Delim) bool { t, err := dec.Token(); return err == nil && t == want }
	if !token('[') {
		return nil, domain.ErrBadRequest
	}
	var items []domain.InboxItem
	seen := map[string]domain.InboxItem{}
	for dec.More() {
		if len(items) >= 32 || !token('{') {
			return nil, domain.ErrBadRequest
		}
		var item domain.InboxItem
		fields := map[string]*string{"id": &item.ID, "version": &item.Version, "title": &item.Title, "body": &item.Body}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, domain.ErrBadRequest
			}
			key, _ := k.(string)
			dst := fields[key]
			if dst == nil || dec.Decode(dst) != nil || strings.TrimSpace(*dst) == "" || strings.ContainsRune(*dst, 0) {
				return nil, domain.ErrBadRequest
			}
			delete(fields, key)
		}
		if !token('}') || len(fields) != 0 || len(item.ID) > 128 || len(item.Version) > 128 || len(item.Title) > 512 || strings.ContainsAny(item.ID+item.Version+item.Title, "\r\n") {
			return nil, domain.ErrBadRequest
		}
		if prev, ok := seen[item.ID]; ok && prev != item {
			return nil, domain.ErrBadRequest
		}
		seen[item.ID] = item
		items = append(items, item)
	}
	if !token(']') {
		return nil, domain.ErrBadRequest
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, domain.ErrBadRequest
	}
	return items, nil
}
