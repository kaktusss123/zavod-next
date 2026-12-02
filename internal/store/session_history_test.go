package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionHistoryAbortsAfterCascadeDeleteBetweenEventPages(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: id, Text: strings.Repeat("x", historyPageTarget+1),
	}); err != nil {
		t.Fatal(err)
	}

	var eventPages int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		if got := s.historyReaders.Stats().InUse; got != 0 {
			t.Errorf("%d SQLite history connections in use during send", got)
		}
		if len(page.Events) == 0 {
			return nil
		}
		eventPages++
		if eventPages > 1 {
			t.Fatal("sent another event page after the cascading delete")
		}
		_, err := s.DeleteSession(ctx, id)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) || eventPages != 1 {
		t.Fatalf("read returned %v after %d event pages, want not found after one page", err, eventPages)
	}
}

func TestSessionHistoryReleasesAnonymousSpoolOnCancellation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		SessionID: id, Text: strings.Repeat("x", historyPageTarget+1),
	}); err != nil {
		t.Fatal(err)
	}

	var pages int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		pages++
		if page.Session == nil || pages != 1 {
			t.Fatal("sent a page after cancellation")
		}
		if used := s.historySpoolBytes.Load(); used <= historyPageTarget {
			t.Fatalf("large baseline reserved only %d spool bytes", used)
		}
		entries, err := os.ReadDir(tmp)
		if err != nil || len(entries) != 0 {
			t.Fatalf("active spool has directory entries %v: %v", entries, err)
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || pages != 1 {
		t.Fatalf("read returned %v after %d pages, want cancellation after header", err, pages)
	}
	if used := s.historySpoolBytes.Load(); used != 0 {
		t.Errorf("canceled baseline still reserves %d spool bytes", used)
	}
}
