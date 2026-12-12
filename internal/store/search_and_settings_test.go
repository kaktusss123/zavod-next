package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustMarshalPayload(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return b
}

func TestSearchSessionsFTS5AndNodeSettingsCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, filepath.Join(t.TempDir(), "fts5.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// 1. Create two sessions and append finalized + delta messages.
	res1, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Отладка будильника snooze",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession 1: %v", err)
	}
	res2, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Сборка релиза",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}

	// Delta chunks must NOT pollute FTS5; finalized messages MUST be indexed.
	if _, err := st.AppendEvents(ctx, res1.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(res1.Session.ID),
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "deltaOnlyKeywordXYZ",
				Delta: true,
			}),
		},
		{
			StreamID: rootStreamID(res1.Session.ID),
			TurnID:   "turn-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "Проверили синхронизацию WebSocket и исправили гонку при старте каталога.",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents 1: %v", err)
	}

	if _, err := st.AppendEvents(ctx, res2.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(res2.Session.ID),
			TurnID:   "turn-2",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: "Обновили тарифы моделей gpt-5.4-mini и добавили клонирование.",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents 2: %v", err)
	}

	// Delta text is ignored.
	deltaRes, err := st.SearchSessions(ctx, "local", "deltaOnlyKeywordXYZ", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions delta: %v", err)
	}
	if len(deltaRes.Hits) != 0 {
		t.Fatalf("expected 0 hits for delta-only text, got %+v", deltaRes.Hits)
	}

	// Cyrillic prefix search matches finalized message body & builds snippet.
	msgRes, err := st.SearchSessions(ctx, "local", "синхронизац WebSocket", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions message: %v", err)
	}
	if len(msgRes.Hits) != 1 || msgRes.Hits[0].SessionID != res1.Session.ID || msgRes.Hits[0].Role != "assistant" {
		t.Fatalf("unexpected message search hits: %+v", msgRes.Hits)
	}
	if !strings.Contains(msgRes.Hits[0].Snippet, "WebSocket") {
		t.Fatalf("expected snippet to include match, got %q", msgRes.Hits[0].Snippet)
	}

	// Hyphenated / punctuated query must never trigger FTS5 syntax error.
	punctRes, err := st.SearchSessions(ctx, "local", `gpt-5.4-mini "OR" :*`, 10, true)
	if err != nil {
		t.Fatalf("SearchSessions punctuated: %v", err)
	}
	if punctRes.Hits == nil {
		t.Fatalf("expected non-nil hits slice")
	}

	hypRes, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions hyphenated: %v", err)
	}
	if len(hypRes.Hits) != 1 || hypRes.Hits[0].SessionID != res2.Session.ID {
		t.Fatalf("unexpected hyphenated hits: %+v", hypRes.Hits)
	}

	// Archiving session 2 hides it when includeArchived=false, keeps it when true.
	arch := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: res2.Session.ID,
		Archived:  &arch,
	}); err != nil {
		t.Fatalf("PatchSession archive: %v", err)
	}
	noArch, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, false)
	if err != nil || len(noArch.Hits) != 0 {
		t.Fatalf("expected archived session excluded when includeArchived=false, got %+v (%v)", noArch.Hits, err)
	}
	withArch, err := st.SearchSessions(ctx, "local", "gpt-5.4-mini", 10, true)
	if err != nil || len(withArch.Hits) != 1 || !withArch.Hits[0].Archived {
		t.Fatalf("expected archived hit when includeArchived=true, got %+v (%v)", withArch.Hits, err)
	}

	// Deleting session 1 removes all its FTS5 entries immediately via trigger.
	if _, err := st.DeleteSession(ctx, res1.Session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	afterDel, err := st.SearchSessions(ctx, "local", "WebSocket", 10, true)
	if err != nil || len(afterDel.Hits) != 0 {
		t.Fatalf("expected deleted session removed from FTS5, got %+v (%v)", afterDel.Hits, err)
	}

	// Delta-only assistant chunks (agy style) are indexed on terminal turn event.
	resAgy, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Agy streaming session",
		Harness: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession agy: %v", err)
	}
	agyEvents := make([]domain.NewStreamEvent, 0, 5)
	for _, chunk := range []string{"Streaming ", "café ", "Quant", "umAgyNeedle done."} {
		agyEvents = append(agyEvents, domain.NewStreamEvent{
			StreamID: rootStreamID(resAgy.Session.ID),
			TurnID:   "turn-agy-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  chunk,
				Delta: true,
			}),
		})
	}
	agyEvents = append(agyEvents, domain.NewStreamEvent{
		StreamID: rootStreamID(resAgy.Session.ID),
		TurnID:   "turn-agy-1",
		Kind:     domain.StreamEventKindTurn,
		PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
			Kind:   domain.StreamEventKindTurn,
			Status: domain.TurnStatusCompleted,
		}),
	})
	if _, err := st.AppendEvents(ctx, resAgy.Session.ID, agyEvents); err != nil {
		t.Fatalf("AppendEvents agy: %v", err)
	}
	agyRes, err := st.SearchSessions(ctx, "local", `"cafe", QuantumAgyNeedle`, 10, true)
	if err != nil || len(agyRes.Hits) != 1 || agyRes.Hits[0].SessionID != resAgy.Session.ID || agyRes.Hits[0].TurnID != "turn-agy-1" {
		t.Fatalf("expected agy delta-only + diacritic/punct hit, got %+v (%v)", agyRes.Hits, err)
	}

	// Many matching messages in one session must not crowd out another matching session.
	resNoisy, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Noisy session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession noisy: %v", err)
	}
	noisyEvents := make([]domain.NewStreamEvent, 0, 60)
	for i := range 60 {
		noisyEvents = append(noisyEvents, domain.NewStreamEvent{
			StreamID: rootStreamID(resNoisy.Session.ID),
			TurnID:   "turn-noisy",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "CrowdTestToken occurrence " + string(rune('a'+(i%26))),
			}),
		})
	}
	if _, err := st.AppendEvents(ctx, resNoisy.Session.ID, noisyEvents); err != nil {
		t.Fatalf("AppendEvents noisy: %v", err)
	}
	resQuiet, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "CrowdTestToken title session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession quiet: %v", err)
	}
	crowdRes, err := st.SearchSessions(ctx, "local", "CrowdTestToken", 10, true)
	if err != nil || len(crowdRes.Hits) != 2 {
		t.Fatalf("expected both noisy and quiet sessions in deduplicated SQL search, got %+v (%v)", crowdRes.Hits, err)
	}
	foundQuiet := false
	for _, h := range crowdRes.Hits {
		if h.SessionID == resQuiet.Session.ID {
			foundQuiet = true
		}
	}
	if !foundQuiet {
		t.Fatalf("quiet session %s was crowded out by noisy session hits: %+v", resQuiet.Session.ID, crowdRes.Hits)
	}

	// Secret child stream hit ranked #1 must not shadow a public root hit in the same session.
	resMixed, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		Title:   "Mixed public and secret child session",
		Harness: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession mixed: %v", err)
	}
	secretChildID := resMixed.Session.ID + ":secret-child"
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:             secretChildID,
		SessionID:      resMixed.Session.ID,
		ParentStreamID: rootStreamID(resMixed.Session.ID),
		Role:           domain.StreamRoleSubagent,
		Title:          "secret worker",
		Harness:        "codex",
		Status:         domain.StreamStatusCompleted,
	}); err != nil {
		t.Fatalf("UpsertStream secret child: %v", err)
	}
	if _, err := st.AppendEvents(ctx, resMixed.Session.ID, []domain.NewStreamEvent{
		{
			StreamID: rootStreamID(resMixed.Session.ID),
			TurnID:   "turn-mixed-root",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck mentioned once in root stream.",
			}),
		},
		{
			StreamID:         rootStreamID(resMixed.Session.ID),
			TurnID:           "turn-mixed-root",
			Kind:             domain.StreamEventKindToolCall,
			SecretToolCallID: "tc-secret-child",
			PayloadJSON: mustMarshalPayload(t, domain.ToolCallEventPayload{
				Kind:          domain.StreamEventKindToolCall,
				ToolCallID:    "tc-secret-child",
				Name:          "subagent",
				Status:        domain.ToolCallStatusCompleted,
				ChildStreamID: secretChildID,
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 1",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 2",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 3",
			}),
		},
		{
			StreamID: secretChildID,
			TurnID:   "turn-mixed-secret",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "assistant",
				Text: "PublicRootHitShadowCheck PublicRootHitShadowCheck secret child text 4",
			}),
		},
	}); err != nil {
		t.Fatalf("AppendEvents mixed: %v", err)
	}
	mixedRes, err := st.SearchSessions(ctx, "local", "PublicRootHitShadowCheck", 10, true)
	if err != nil || len(mixedRes.Hits) != 1 {
		t.Fatalf("expected public root hit when secret child ranks first, got %+v (%v)", mixedRes.Hits, err)
	}
	if mixedRes.Hits[0].SessionID != resMixed.Session.ID || mixedRes.Hits[0].TurnID != "turn-mixed-root" {
		t.Fatalf("unexpected mixed hit: %+v", mixedRes.Hits[0])
	}
	if strings.Contains(mixedRes.Hits[0].Snippet, "secret child text") {
		t.Fatalf("secret child snippet leaked: %+v", mixedRes.Hits[0])
	}

	// 2. Versioned NodeSettings CAS lifecycle.
	initial, err := st.GetNodeSettings(ctx)
	if err != nil {
		t.Fatalf("GetNodeSettings initial: %v", err)
	}
	if initial.Version != 0 || initial.Settings.FeedColumnWidth != "normal" {
		t.Fatalf("unexpected initial settings: %+v", initial)
	}

	updated, err := st.UpdateNodeSettings(ctx, 0, domain.NodeSettings{
		FeedColumnWidth:      "wide",
		ReadingFont:          "mono",
		BusySubmitMode:       "queue",
		ActionGroupDefault:   "expanded",
		NotificationsEnabled: true,
		NotificationsSound:   true,
		PermissionRules: map[string]domain.HarnessPermissionRules{
			"codex": {Allow: []string{"git status*", "git status*"}, Deny: []string{"rm -rf*"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateNodeSettings v0->v1: %v", err)
	}
	if updated.Version != 1 || updated.Settings.FeedColumnWidth != "wide" || len(updated.Settings.PermissionRules["codex"].Allow) != 1 {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	// Stale expectedVersion=0 must fail with ErrConflict.
	if _, err := st.UpdateNodeSettings(ctx, 0, updated.Settings); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale version, got %v", err)
	}

	// Re-reading returns persisted v1 settings cleanly.
	reread, err := st.GetNodeSettings(ctx)
	if err != nil || reread.Version != 1 || reread.Settings.ReadingFont != "mono" || !reread.Settings.NotificationsEnabled {
		t.Fatalf("unexpected reread settings: %+v (%v)", reread, err)
	}
}

func TestSearchFTS5EmptyFinalMessageDoesNotBlockStreamingDeltas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-fts-empty-final",
		Title:     "Interrupted Pi stream",
		Harness:   "pi",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := created.Session.ID

	_, err = st.AppendEvents(ctx, sid, []domain.NewStreamEvent{
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "UniqueInterruptedTokenXYZ partial reply",
				Delta: true,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindMessage,
			PayloadJSON: mustMarshalPayload(t, domain.MessageEventPayload{
				Kind:  domain.StreamEventKindMessage,
				Role:  "assistant",
				Text:  "   ",
				Delta: false,
			}),
		},
		{
			StreamID: "root",
			TurnID:   "turn-int-1",
			Kind:     domain.StreamEventKindTurn,
			PayloadJSON: mustMarshalPayload(t, domain.TurnEventPayload{
				Kind:   domain.StreamEventKindTurn,
				Status: domain.TurnStatusInterrupted,
			}),
		},
	})
	if err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}

	hits, err := st.SearchSessions(ctx, "local", "UniqueInterruptedTokenXYZ", 20, false)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(hits.Hits) != 1 || hits.Hits[0].SessionID != sid {
		t.Fatalf("expected interrupted delta reply to be indexed despite empty final message, got %+v", hits.Hits)
	}
}
