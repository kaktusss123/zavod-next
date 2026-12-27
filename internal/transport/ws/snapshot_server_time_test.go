package ws

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestSnapshotAndHistoryFramesCarryServerTime(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

	shellRaw, err := encodeShellSnapshot(domain.ShellSnapshot{
		NodeID:     "local",
		NodeEpoch:  "epoch-1",
		Seq:        4,
		ServerTime: &fixed,
	})
	if err != nil {
		t.Fatalf("encodeShellSnapshot: %v", err)
	}
	var shellFrame api.ShellSnapshotFrame
	if err := json.Unmarshal(shellRaw, &shellFrame); err != nil {
		t.Fatalf("unmarshal shell snapshot: %v", err)
	}
	if shellFrame.ServerTime == nil || !shellFrame.ServerTime.Equal(fixed) {
		t.Fatalf("shell snapshot serverTime = %v, want %v", shellFrame.ServerTime, fixed)
	}

	sessRaw, err := encodeSessionSnapshot("sub-1", "local", domain.SessionSnapshot{
		NodeID:     "local",
		NodeEpoch:  "epoch-1",
		Seq:        9,
		ServerTime: &fixed,
		Session: domain.Session{
			ID: "s-1", Title: "Task", Harness: "codex", Status: domain.SessionStatusIdle,
			CreatedAt: fixed, UpdatedAt: fixed,
		},
	})
	if err != nil {
		t.Fatalf("encodeSessionSnapshot: %v", err)
	}
	var sessFrame api.SessionSnapshotFrame
	if err := json.Unmarshal(sessRaw, &sessFrame); err != nil {
		t.Fatalf("unmarshal session snapshot: %v", err)
	}
	if sessFrame.ServerTime == nil || !sessFrame.ServerTime.Equal(fixed) {
		t.Fatalf("session snapshot serverTime = %v, want %v", sessFrame.ServerTime, fixed)
	}

	histRaw, err := encodeSessionHistory(&activeSessionSub{
		subID: "sub-2", clientNodeID: "local", sessionID: "s-1",
	}, domain.SessionHistoryPage{
		NodeEpoch: "epoch-1", BaseSeq: 9, Seq: 9, Index: 0, Done: true,
		ServerTime: &fixed,
	})
	if err != nil {
		t.Fatalf("encodeSessionHistory: %v", err)
	}
	var histFrame api.SessionHistoryFrame
	if err := json.Unmarshal(histRaw, &histFrame); err != nil {
		t.Fatalf("unmarshal session history: %v", err)
	}
	if histFrame.ServerTime == nil || !histFrame.ServerTime.Equal(fixed) {
		t.Fatalf("session history serverTime = %v, want %v", histFrame.ServerTime, fixed)
	}
}

func TestLegacyPeerFramesDoNotUseHubTime(t *testing.T) {
	t.Parallel()
	check := func(raw []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if _, ok := frame["serverTime"]; ok {
			t.Errorf("%s unexpectedly includes hub time", frame["type"])
		}
	}
	check(encodeShellSnapshot(domain.ShellSnapshot{NodeID: "peer"}))
	check(encodeSessionSnapshot("sub", "peer", domain.SessionSnapshot{}))
	check(encodeSessionHistory(&activeSessionSub{clientNodeID: "peer"}, domain.SessionHistoryPage{Done: true}))
}
