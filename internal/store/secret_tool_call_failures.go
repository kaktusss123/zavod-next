package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

type volatileSecretEntry struct {
	key        secretToolCallKey
	needsProof bool
}

func secretKeyFromEvent(sessionID string, ne domain.NewStreamEvent) (secretToolCallKey, bool) {
	if strings.TrimSpace(ne.SecretToolCallID) == "" || strings.TrimSpace(ne.TurnID) == "" {
		return secretToolCallKey{}, false
	}
	return secretToolCallKey{
		streamID:   resolveStreamID(sessionID, ne.StreamID),
		turnID:     ne.TurnID,
		toolCallID: ne.SecretToolCallID,
	}, true
}

// eventSecretKey returns the exact tool-call address marked by ne, either via
// explicit SecretToolCallID or a consistent structural secret marker in its payload.
func eventSecretKey(sessionID string, ne domain.NewStreamEvent) (secretToolCallKey, bool) {
	if k, ok := secretKeyFromEvent(sessionID, ne); ok {
		return k, true
	}
	if ne.SecretMarkExistingOnly || !domain.MayContainSecretMarkerBytes(ne.PayloadJSON) {
		return secretToolCallKey{}, false
	}
	info := inspectEventForSecret(sessionID, resolveStreamID(sessionID, ne.StreamID), ne)
	return info.key, info.hasKey && info.directSecret
}

func extractSecretToolCallKeys(sessionID string, events []domain.NewStreamEvent) []secretToolCallKey {
	var keys []secretToolCallKey
	for _, ne := range events {
		if k, ok := eventSecretKey(sessionID, ne); ok {
			keys = append(keys, k)
		}
	}
	return keys
}

func (s *Store) recordVolatileSecretKeys(sessionID string, keys []secretToolCallKey, needsProof bool) {
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	if s.volatileSecrets == nil {
		s.volatileSecrets = make(map[string]map[secretToolCallKey]bool)
	}
	set := s.volatileSecrets[sessionID]
	if set == nil {
		set = make(map[secretToolCallKey]bool, len(keys))
		s.volatileSecrets[sessionID] = set
	}
	for _, k := range keys {
		if wasUnverified, exists := set[k]; exists && !wasUnverified {
			continue
		}
		set[k] = needsProof
	}
}

func (s *Store) recordFailedSecretMarks(
	sessionID string,
	events []domain.NewStreamEvent,
	absentInTx secretToolCallKey,
) {
	var (
		verified   []secretToolCallKey
		unverified []secretToolCallKey
	)
	// A failed writer must leave the publication lock without waiting for
	// a reader. Each projection proves any unconfirmed address in its own
	// snapshot until a writer can settle it.
	if absentInTx != (secretToolCallKey{}) {
		s.setProvisionalSecretProof(sessionID, absentInTx, false)
	}
	for _, ne := range events {
		key, ok := eventSecretKey(sessionID, ne)
		if !ok || key == absentInTx {
			continue
		}
		if !ne.SecretMarkExistingOnly {
			verified = append(verified, key)
			continue
		}
		unverified = append(unverified, key)
	}
	s.recordVolatileSecretKeys(sessionID, verified, false)
	s.recordVolatileSecretKeys(sessionID, unverified, true)
	s.recordVolatileUncertainTargets(sessionID, events)
}

func (s *Store) clearVolatileSecretToolCalls(sessionID string, events []domain.NewStreamEvent) {
	s.clearVolatileSecretKeys(sessionID, extractSecretToolCallKeys(sessionID, events))
	s.clearVolatileUncertainTargets(sessionID, events)
}

func (s *Store) clearVolatileSecretKeys(sessionID string, keys []secretToolCallKey) {
	if len(keys) == 0 {
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if len(set) == 0 {
		return
	}
	for _, k := range keys {
		delete(set, k)
	}
	if len(set) == 0 {
		delete(s.volatileSecrets, sessionID)
	}
}

func (s *Store) snapshotVolatileSecretKeys(sessionID string) []secretToolCallKey {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if len(set) == 0 {
		return nil
	}
	keys := make([]secretToolCallKey, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b secretToolCallKey) int {
		if c := cmp.Compare(a.streamID, b.streamID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.turnID, b.turnID); c != 0 {
			return c
		}
		return cmp.Compare(a.toolCallID, b.toolCallID)
	})
	return keys
}

func (s *Store) clearSessionVolatileSecrets(sessionID string) {
	s.secretMu.Lock()
	delete(s.volatileSecrets, sessionID)
	delete(s.volatileUncertainSecrets, sessionID)
	s.secretMu.Unlock()
}

func (s *Store) volatileSecretProof(sessionID, streamID, turnID, toolCallID string) (needsProof, tracked bool) {
	if streamID == "" || turnID == "" || toolCallID == "" {
		return false, false
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	needsProof, tracked = s.volatileSecrets[sessionID][secretToolCallKey{
		streamID: streamID, turnID: turnID, toolCallID: toolCallID,
	}]
	return needsProof, tracked
}

func (s *Store) setProvisionalSecretProof(sessionID string, key secretToolCallKey, exists bool) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	set := s.volatileSecrets[sessionID]
	if !set[key] {
		return
	}
	if exists {
		set[key] = false
		return
	}
	delete(set, key)
	if len(set) == 0 {
		delete(s.volatileSecrets, sessionID)
	}
}

func (s *Store) snapshotVolatileSecrets(sessionID string) []volatileSecretEntry {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	entries := s.volatileSecrets[sessionID]
	snapshot := make([]volatileSecretEntry, 0, len(entries))
	for key, needsProof := range entries {
		snapshot = append(snapshot, volatileSecretEntry{key: key, needsProof: needsProof})
	}
	return snapshot
}

// Prove outstanding addresses before this transaction creates any new tool
// call or permission dialog. The snapshot represents the committed state
// before this transaction writes, so a later rollback cannot change the
// proof. A failed closing mark applies only to an address already present.
func (s *Store) proveVolatileSecretAddressesTx(ctx context.Context, q *db.Queries, sessionID string) error {
	for _, entry := range s.snapshotVolatileSecrets(sessionID) {
		if !entry.needsProof {
			continue
		}
		key := entry.key
		proof, err := lookupExistingSecretAddressTx(ctx, q, sessionID, key.streamID, key.turnID, key.toolCallID)
		if err != nil {
			return err
		}
		s.setProvisionalSecretProof(sessionID, key, proof.found)
	}
	return nil
}

// resolveVolatileSecretToolCallsTx overlays proven volatile keys onto the read
// projection without mutating volatileSecrets: a pinned read snapshot may not
// see later commits. The writer proves or clears each provisional address.
func (s *Store) resolveVolatileSecretToolCallsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	set secretToolCallSet,
) (secretToolCallSet, bool, error) {
	snapshot := s.snapshotVolatileSecrets(sessionID)

	var hasVolatile bool
	for _, entry := range snapshot {
		if entry.needsProof {
			existing, err := lookupExistingSecretAddressTx(ctx, q, sessionID, entry.key.streamID, entry.key.turnID, entry.key.toolCallID)
			if err != nil {
				return nil, false, err
			}
			if !existing.found {
				continue
			}
		}
		if set == nil {
			set = make(secretToolCallSet, len(snapshot))
		}
		set[entry.key] = struct{}{}
		hasVolatile = true
	}
	return set, hasVolatile, nil
}

func (s *Store) flushVolatileSecretsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	now time.Time,
) ([]secretToolCallKey, int64, error) {
	keys := s.snapshotVolatileSecretKeys(sessionID)
	if len(keys) == 0 {
		return nil, 0, nil
	}
	flushed := make([]secretToolCallKey, 0, len(keys))
	var maxSeq int64
	for _, k := range keys {
		ev, err := s.applyExistingSecretMarkTx(ctx, q, sessionID, k.streamID, domain.NewStreamEvent{
			StreamID:               k.streamID,
			TurnID:                 k.turnID,
			Kind:                   domain.StreamEventKindToolCall,
			SecretToolCallID:       k.toolCallID,
			SecretMarkExistingOnly: true,
		}, now)
		if errors.Is(err, domain.ErrNotFound) {
			flushed = append(flushed, k)
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if ev != nil && ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		flushed = append(flushed, k)
	}
	return flushed, maxSeq, nil
}
