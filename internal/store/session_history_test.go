package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestHistoryPreviewIsBoundedAndSeparateFromReplay(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	session, err := s.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := session.Session.ID
	rows := make([]domain.NewStreamEvent, 160)
	for i := range rows {
		rows[i] = domain.NewStreamEvent{
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"reply"}`),
		}
	}
	// Dropping this action would merge otherwise separate streaming replies.
	rows[len(rows)-18] = domain.NewStreamEvent{
		Kind:        domain.StreamEventKindToolCall,
		PayloadJSON: json.RawMessage(`{"kind":"tool_call","toolCallId":"boundary","name":"read","status":"completed"}`),
	}
	committed, err := s.AppendEvents(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	var epoch string
	var replayed int
	err = s.ReadSessionHistory(ctx, id, "", 0, func(page domain.SessionHistoryPage) error {
		if page.Session != nil {
			epoch = page.NodeEpoch
			if len(page.PreviewEvents) != 64 || len(page.Events) != 0 {
				t.Fatalf("header has %d preview and %d replay events", len(page.PreviewEvents), len(page.Events))
			}
			for i, event := range page.PreviewEvents {
				if event.Seq != committed[len(committed)-64+i].Seq {
					t.Fatalf("unexpected preview sequence at %d: %d", i, event.Seq)
				}
			}
		}
		for _, event := range page.Events {
			if event.Kind == domain.StreamEventKindMessage {
				replayed++
			}
		}
		return nil
	})
	if err != nil || replayed != len(rows)-1 {
		t.Fatalf("replayed %d messages: %v", replayed, err)
	}
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-2].Seq, func(page domain.SessionHistoryPage) error {
		if len(page.PreviewEvents) > 0 {
			t.Fatal("short incremental resume included a preview")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// A long resume also gets a preview, but never skip across an oversized event.
	rows[len(rows)-2].PayloadJSON = json.RawMessage(`{"kind":"message","role":"assistant","text":"` + strings.Repeat("x", 256<<10) + `"}`)
	more, err := s.AppendEvents(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadSessionHistory(ctx, id, epoch, committed[len(committed)-1].Seq, func(page domain.SessionHistoryPage) error {
		if page.Session != nil && (len(page.PreviewEvents) != 1 || page.PreviewEvents[0].Seq != more[len(more)-1].Seq) {
			t.Fatalf("expected only the event after the oversized message, got %d events", len(page.PreviewEvents))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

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
