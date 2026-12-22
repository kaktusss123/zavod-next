package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type crqEvidence struct {
	domain.ChangeRequestRef
	source domain.ChangeRequestSource
}

func (r crqEvidence) key() string {
	return domain.ChangeRequestKey(r.Provider, r.Host, r.RepoPath, r.Number)
}

func (r crqEvidence) stub(project string) domain.ChangeRequest {
	return domain.ChangeRequest{Provider: r.Provider, Host: r.Host, RepoPath: r.RepoPath, Number: r.Number,
		ProjectName: project, URL: r.URL, State: domain.ChangeRequestStateUnknown, CIState: domain.ChangeRequestCIStateUnknown,
		Source: r.source, UpdatedAt: time.Now().UTC()}
}

// Process committed events identically during live delivery and replay. The
// scanner retains only bounded message fragments, not a copy of the history.
type crqScanner struct {
	hosts crqHosts
	rt    *sessionRuntime
	found []crqEvidence
	// Old event links had no provenance. Only reconsider links actually observed
	// in tool payloads, and only after a complete pass over the session.
	legacy     map[string]domain.ChangeRequest
	incidental map[string]bool
	branchHint bool
}

func (s *crqScanner) add(ref domain.ChangeRequestRef, source domain.ChangeRequestSource) {
	link := crqEvidence{ref, source}
	for i, prev := range s.found {
		if prev.key() == link.key() {
			if source.Priority() > prev.source.Priority() {
				s.found[i] = link
			}
			return
		}
	}
	// An older link must be considered even after the discovery budget is full.
	if _, old := s.legacy[link.key()]; old || len(s.found) < crqMaxEventRefsPerSession {
		s.found = append(s.found, link)
	}
}

func (s *crqScanner) scan(ev domain.StreamEvent) {
	switch ev.Kind {
	case domain.StreamEventKindToolCall:
		legacy := len(s.legacy) > 0 && bytes.Contains(ev.PayloadJSON, []byte("://"))
		if !legacy && !bytes.Contains(ev.PayloadJSON, []byte("completed")) {
			return
		}
		var p domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) != nil {
			return
		}
		if legacy {
			// Compare canonical identities, not URL prefixes (e.g. #1 and #142).
			for _, field := range []string{p.Output, p.RawArguments, p.Summary} {
				for _, ref := range domain.ExtractChangeRequestRefs(field, s.hosts.github, s.hosts.gitlab) {
					key := domain.ChangeRequestKey(ref.Provider, ref.Host, ref.RepoPath, ref.Number)
					if _, ok := s.legacy[key]; ok {
						s.incidental[key] = true
					}
				}
			}
		}
		if ref, ok := s.hosts.action(p); ok {
			s.add(ref, domain.ChangeRequestSourceAction)
		}
	case domain.StreamEventKindMessage:
		if normalizeStreamID(ev.SessionID, ev.StreamID) != rootStreamID(ev.SessionID) {
			return
		}
		var p domain.MessageEventPayload
		if json.Unmarshal(ev.PayloadJSON, &p) != nil {
			return
		}
		if p.Role != "user" {
			// A report can prompt a branch check. Its prose never owns a link.
			if p.Role == "assistant" && !p.Delta && (strings.Contains(p.Text, "/pull/") || strings.Contains(p.Text, "/merge_requests/")) {
				s.branchHint = true
			}
			return
		}
		if p.Delta {
			for _, text := range s.rt.appendCRQDelta(ev.StreamID, ev.TurnID, p.Role, p.Text) {
				s.message(text)
			}
			return
		}
		if strings.TrimSpace(p.Text) != "" {
			s.rt.clearCRQDelta(ev.StreamID, ev.TurnID, p.Role)
			s.message(p.Text)
		}
	case domain.StreamEventKindTurn:
		if p, ok := decodeRootLifecycleTurn(ev.PayloadJSON); ok && isTerminalTurnStatus(p.Status) {
			for _, text := range s.rt.flushCRQDelta(ev.StreamID, ev.TurnID) {
				s.message(text)
			}
		}
	}
}

// Tokenize the enclosing URL before parsing its path. A link embedded in a
// redirect query or a prefix of a malformed ID is not a separate target.
var crqMessageURL = regexp.MustCompile(`(?:^|[[:space:]<("'\[])(https?://[^[:space:]<>()"'\[\]]+)`)

func (s *crqScanner) message(text string) {
	if !strings.Contains(text, "://") {
		return
	}
	// Ignore quoted replies, fenced examples, and inline code. A normal Markdown
	// link remains actionable, including links with a fragment or a diff path.
	var prose strings.Builder
	var fence string
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue
		}
		for {
			prefix, rest, ok := strings.Cut(line, "`")
			prose.WriteString(prefix)
			prose.WriteByte('\n')
			if !ok {
				break
			}
			width := 1 + len(rest) - len(strings.TrimLeft(rest, "`"))
			_, line, ok = strings.Cut(rest[width-1:], strings.Repeat("`", width))
			if !ok {
				break
			}
		}
	}
	for _, m := range crqMessageURL.FindAllStringSubmatch(prose.String(), -1) {
		if ref, ok := s.hosts.link(strings.TrimRight(m[1], ".,;:!?")); ok {
			s.add(ref, domain.ChangeRequestSourceMessage)
		}
	}
}

func (e *Engine) scheduleEventChangeRequestScan(events []domain.StreamEvent) {
	if e.crqs == nil || e.forge == nil || len(events) == 0 {
		return
	}
	id := events[0].SessionID
	if id == "" {
		return
	}
	var scan crqScanner
	for _, ev := range events {
		if ev.SessionID != id {
			continue
		}
		switch ev.Kind {
		case domain.StreamEventKindToolCall:
			if !bytes.Contains(ev.PayloadJSON, []byte("completed")) {
				continue
			}
		case domain.StreamEventKindMessage:
			if !bytes.Contains(ev.PayloadJSON, []byte("user")) && !bytes.Contains(ev.PayloadJSON, []byte("://")) {
				continue
			}
		case domain.StreamEventKindTurn:
		default:
			continue
		}
		if scan.rt == nil {
			gh, gl := e.forge.KnownHosts()
			scan = crqScanner{rt: e.getOrCreateRuntime(id), hosts: crqHosts{gh, gl}}
		}
		scan.scan(ev)
	}
	if scan.branchHint {
		e.scheduleSessionCRQRefresh(id)
	}
	if len(scan.found) == 0 {
		return
	}
	e.stateMu.RLock()
	if e.shuttingDown {
		e.stateMu.RUnlock()
		return
	}
	e.wg.Add(1)
	e.stateMu.RUnlock()
	go func() {
		defer e.wg.Done()
		select {
		case e.crqSem <- struct{}{}:
			defer func() { <-e.crqSem }()
		case <-e.baseCtx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(e.baseCtx, 25*time.Second)
		defer cancel()
		e.ingestDetectedChangeRequestRefs(ctx, id, scan.found)
	}()
}

func (e *Engine) scanCRQHistory(ctx context.Context, id string, hosts crqHosts, existing []domain.ChangeRequest) ([]crqEvidence, []domain.ChangeRequest, error) {
	scan := crqScanner{rt: &sessionRuntime{}, hosts: hosts, legacy: make(map[string]domain.ChangeRequest), incidental: make(map[string]bool)}
	for _, item := range existing {
		if item.Source == domain.ChangeRequestSourceEvent {
			scan.legacy[domain.ChangeRequestKey(item.Provider, item.Host, item.RepoPath, item.Number)] = item
		}
	}
	finish := func() ([]crqEvidence, []domain.ChangeRequest, error) {
		for _, link := range scan.found {
			delete(scan.incidental, link.key())
		}
		var discard []domain.ChangeRequest
		for key := range scan.incidental {
			discard = append(discard, scan.legacy[key])
		}
		return scan.found, discard, nil
	}

	// Prefer paginated full-history streaming when the store supports it so
	// compacted sessions scan every sealed chunk and raw tail in bounded pages
	// without tripping stale-cursor resync guards.
	if reader, ok := e.store.(domain.SessionHistoryReader); ok {
		err := reader.ReadSessionHistory(ctx, id, "", 0, domain.SessionHistoryOpts{DeferToolBodies: false}, func(page domain.SessionHistoryPage) error {
			for _, ev := range page.Events {
				scan.scan(ev)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		return finish()
	}

	var cursor int64
	// Bound work even if events are being appended faster than we can read.
	// A partial or redacted cursor must never remove an existing link.
	const maxBatches = 256
	for range maxBatches {
		events, more, err := e.store.ReadEventsAfter(ctx, id, cursor, crqHistoryScanEventLimit)
		if err != nil {
			return nil, nil, err
		}
		if more && (len(events) == 0 || events[len(events)-1].Seq <= cursor) {
			return scan.found, nil, nil
		}
		for _, ev := range events {
			scan.scan(ev)
			cursor = ev.Seq
		}
		if !more {
			return finish()
		}
	}
	return scan.found, nil, nil
}
