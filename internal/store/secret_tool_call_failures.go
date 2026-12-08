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

// One failed append shares this budget across every unproven address.
const secretReadLookupBudget = 2 * time.Millisecond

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

func extractSecretToolCallKeys(sessionID string, events []domain.NewStreamEvent) []secretToolCallKey {
	var keys []secretToolCallKey
	for _, ne := range events {
		if k, ok := secretKeyFromEvent(sessionID, ne); ok {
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

func (s *Store) lookupExistingSecretAddressReadOnly(
	ctx context.Context,
	sessionID string,
	key secretToolCallKey,
) (existingSecretAddress, error) {
	if s.readers == nil {
		return existingSecretAddress{}, errors.New("reader pool unavailable")
	}
	var existing existingSecretAddress
	err := s.withReaderTx(ctx, func(q *db.Queries) error {
		var lookupErr error
		existing, lookupErr = lookupExistingSecretAddressTx(ctx, q, sessionID, key.streamID, key.turnID, key.toolCallID)
		return lookupErr
	})
	return existing, err
}

func (s *Store) recordFailedSecretMarks(
	ctx context.Context,
	sessionID string,
	events []domain.NewStreamEvent,
	provenInTx map[secretToolCallKey]bool,
	absentInTx secretToolCallKey,
) {
	var (
		verified   []secretToolCallKey
		unverified []secretToolCallKey
	)
	// This diagnostic read runs while the engine orders publication.
	// Share a short budget and preserve unproven addresses for the normal
	// reader projection and writer flush when readers are busy.
	lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), secretReadLookupBudget)
	defer cancel()
	for _, ne := range events {
		key, ok := secretKeyFromEvent(sessionID, ne)
		if !ok || key == absentInTx {
			continue
		}
		if !ne.SecretMarkExistingOnly || provenInTx[key] {
			verified = append(verified, key)
			continue
		}
		existing, lookupErr := s.lookupExistingSecretAddressReadOnly(lookupCtx, sessionID, key)
		if lookupErr != nil {
			unverified = append(unverified, key)
			continue
		}
		if existing.found {
			verified = append(verified, key)
		}
	}
	s.recordVolatileSecretKeys(sessionID, verified, false)
	s.recordVolatileSecretKeys(sessionID, unverified, true)
}

func (s *Store) clearVolatileSecretToolCalls(sessionID string, events []domain.NewStreamEvent) {
	s.clearVolatileSecretKeys(sessionID, extractSecretToolCallKeys(sessionID, events))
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
	s.secretMu.Unlock()
}

func (s *Store) hasVolatileSecretToolCall(sessionID, streamID, turnID, toolCallID string) bool {
	if streamID == "" || turnID == "" || toolCallID == "" {
		return false
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	_, ok := s.volatileSecrets[sessionID][secretToolCallKey{
		streamID:   streamID,
		turnID:     turnID,
		toolCallID: toolCallID,
	}]
	return ok
}

// resolveVolatileSecretToolCallsTx overlays proven volatile keys onto the read
// projection without mutating volatileSecrets: a pinned read snapshot may not
// see later commits, so cleanup and final proof belong solely to writer flush.
func (s *Store) resolveVolatileSecretToolCallsTx(
	ctx context.Context,
	q *db.Queries,
	sessionID string,
	set secretToolCallSet,
) (secretToolCallSet, bool, error) {
	s.secretMu.Lock()
	volatile := s.volatileSecrets[sessionID]
	if len(volatile) == 0 {
		s.secretMu.Unlock()
		return set, false, nil
	}
	snapshot := make([]volatileSecretEntry, 0, len(volatile))
	for k, needsProof := range volatile {
		snapshot = append(snapshot, volatileSecretEntry{key: k, needsProof: needsProof})
	}
	s.secretMu.Unlock()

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
		ev, _, err := s.applyExistingSecretMarkTx(ctx, q, sessionID, k.streamID, domain.NewStreamEvent{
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
