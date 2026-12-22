package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	toolBodyChunkFormatVersion = 1

	// toolBodyChunkTargetBytes packs merged tool bodies into ~2 MiB uncompressed
	// zstd blocks: high compression ratio across repeated repo paths/outputs and
	// ~1-2 ms single-block random-access decompression on click.
	toolBodyChunkTargetBytes   = 2 << 20
	toolBodyChunkCoalesceBytes = 512 << 10

	toolBodyTierLossless    = 0
	toolBodyTierColdArchive = 1

	toolBodyFlagTruncated     byte = 1 << 0
	toolBodyFlagPruned        byte = 1 << 1
	toolBodyFlagHasSecretFile byte = 1 << 2

	coldArchiveMaxSummaryBytes = 4096
	coldArchiveMaxArgsBytes    = 4096
	coldArchiveMaxOutputBytes  = 4096
	coldArchiveHeadBytes       = 2048
	coldArchiveTailBytes       = 2048
	coldArchiveTrimMarker      = "\n…[сокращено политикой хранения архива]…\n"
	coldArchiveArgsTrimMarker  = "\n…[truncated]…\n"
)

type toolBodyRecord struct {
	Seq             int64
	StreamID        string
	TurnID          string
	ToolCallID      string
	Category        domain.ToolCallCategory
	Status          domain.ToolCallStatus
	Summary         string
	RawArguments    string
	Output          string
	OutputTruncated bool
	OutputPruned    bool
	Error           string
	SecretFile      *domain.SecretFileRef
}

type persistedToolBodyChunk struct {
	blockSeq      int64
	fromSeq       int64
	formatVersion int
	tier          int
	keyHashes     []byte
	payloadZstd   []byte
}

func (r toolBodyRecord) key() historyToolKey {
	return historyToolKey{
		streamID:   r.StreamID,
		turnID:     r.TurnID,
		toolCallID: r.ToolCallID,
	}
}

func (r toolBodyRecord) estimatedBytes() int {
	n := 64 + len(r.StreamID) + len(r.TurnID) + len(r.ToolCallID) +
		len(r.Category) + len(r.Status) + len(r.Summary) +
		len(r.RawArguments) + len(r.Output) + len(r.Error)
	if r.SecretFile != nil {
		n += 128
	}
	return n
}

func mergeToolBodyRecord(dst *toolBodyRecord, src *toolBodyRecord) {
	if src.Seq > dst.Seq {
		dst.Seq = src.Seq
	}
	if src.Category != "" {
		dst.Category = src.Category
	}
	if src.Status != "" {
		dst.Status = src.Status
	}
	if src.Summary != "" {
		dst.Summary = src.Summary
	}
	if src.RawArguments != "" {
		dst.RawArguments = src.RawArguments
	}
	if src.Output != "" {
		dst.Output = src.Output
		dst.OutputTruncated = src.OutputTruncated
		dst.OutputPruned = false
	} else {
		if src.OutputTruncated {
			dst.OutputTruncated = true
		}
		if src.OutputPruned && dst.Output == "" {
			dst.OutputPruned = true
		}
	}
	if src.Error != "" {
		dst.Error = src.Error
	}
	if src.SecretFile != nil {
		cp := *src.SecretFile
		dst.SecretFile = &cp
	}
}

func mergeToolPayloadIntoBody(dst *toolBodyRecord, ev domain.StreamEvent, p *domain.ToolCallEventPayload) {
	if ev.Seq > dst.Seq {
		dst.Seq = ev.Seq
	}
	if dst.StreamID == "" {
		dst.StreamID = ev.StreamID
	}
	if dst.TurnID == "" {
		dst.TurnID = ev.TurnID
	}
	if dst.ToolCallID == "" {
		dst.ToolCallID = p.ToolCallID
	}
	if p.Category != "" {
		dst.Category = p.Category
	}
	if p.Status != "" {
		dst.Status = p.Status
	}
	if p.Summary != "" {
		dst.Summary = p.Summary
	}
	if p.RawArguments != "" {
		dst.RawArguments = p.RawArguments
	}
	if p.Output != "" {
		dst.Output = p.Output
		dst.OutputTruncated = p.OutputTruncated
		dst.OutputPruned = false
	} else if p.OutputTruncated {
		dst.OutputTruncated = true
	}
	if p.Error != "" {
		dst.Error = p.Error
	}
	if p.SecretFile != nil {
		cp := *p.SecretFile
		dst.SecretFile = &cp
	}
}

func toolBodyKeyHash(streamID, turnID, toolCallID string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(streamID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(turnID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(toolCallID))
	return h.Sum64()
}

func encodeToolBodyKeyHashes(records []toolBodyRecord) []byte {
	if len(records) == 0 {
		return []byte{}
	}
	hashes := make([]uint64, len(records))
	for i, r := range records {
		hashes[i] = toolBodyKeyHash(r.StreamID, r.TurnID, r.ToolCallID)
	}
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)
	out := make([]byte, len(hashes)*8)
	for i, v := range hashes {
		binary.BigEndian.PutUint64(out[i*8:], v)
	}
	return out
}

func keyHashesContain(blob []byte, target uint64) bool {
	if len(blob) == 0 || len(blob)%8 != 0 {
		return false
	}
	n := len(blob) / 8
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		v := binary.BigEndian.Uint64(blob[mid*8:])
		if v < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo < n && binary.BigEndian.Uint64(blob[lo*8:]) == target
}

func encodeToolBodyBlock(records []toolBodyRecord) ([]byte, []byte, error) {
	if len(records) == 0 {
		return []byte{}, []byte{}, nil
	}
	est := 16
	for _, r := range records {
		est += r.estimatedBytes()
	}
	raw := make([]byte, 0, est)
	raw = binary.AppendUvarint(raw, uint64(len(records)))
	for _, r := range records {
		raw = binary.AppendVarint(raw, r.Seq)
		raw = appendLengthPrefixedString(raw, r.StreamID)
		raw = appendLengthPrefixedString(raw, r.TurnID)
		raw = appendLengthPrefixedString(raw, r.ToolCallID)
		raw = appendLengthPrefixedString(raw, string(r.Category))
		raw = appendLengthPrefixedString(raw, string(r.Status))

		var (
			flags     byte
			secretRaw []byte
		)
		if r.OutputTruncated {
			flags |= toolBodyFlagTruncated
		}
		if r.OutputPruned {
			flags |= toolBodyFlagPruned
		}
		if r.SecretFile != nil {
			var err error
			secretRaw, err = json.Marshal(r.SecretFile)
			if err != nil {
				return nil, nil, fmt.Errorf("marshal tool body secretFile: %w", err)
			}
			flags |= toolBodyFlagHasSecretFile
		}
		raw = append(raw, flags)
		raw = appendLengthPrefixedString(raw, r.Summary)
		raw = appendLengthPrefixedString(raw, r.RawArguments)
		raw = appendLengthPrefixedString(raw, r.Output)
		raw = appendLengthPrefixedString(raw, r.Error)
		if len(secretRaw) > 0 {
			raw = binary.AppendUvarint(raw, uint64(len(secretRaw)))
			raw = append(raw, secretRaw...)
		}
	}

	compressed, err := zstdCompress(raw)
	if err != nil {
		return nil, nil, err
	}
	return encodeToolBodyKeyHashes(records), compressed, nil
}

func decodeToolBodyBlock(formatVersion int, compressed []byte) ([]toolBodyRecord, error) {
	if formatVersion != toolBodyChunkFormatVersion {
		return nil, fmt.Errorf("unsupported tool body chunk format version: %d", formatVersion)
	}
	if len(compressed) == 0 {
		return nil, nil
	}
	raw, err := zstdDecompress(compressed)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}

	pos := 0
	count, n := binary.Uvarint(raw[pos:])
	if n <= 0 {
		return nil, errors.New("invalid tool body chunk record count")
	}
	pos += n
	if count > 1<<20 {
		return nil, fmt.Errorf("tool body chunk record count out of range: %d", count)
	}

	records := make([]toolBodyRecord, int(count))
	for i := range records {
		seq, n := binary.Varint(raw[pos:])
		if n <= 0 {
			return nil, errors.New("invalid tool body record seq")
		}
		pos += n

		var (
			streamID, turnID, toolCallID, cat, status string
			summary, rawArgs, output, errText         string
		)
		if streamID, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if turnID, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if toolCallID, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if cat, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if status, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if pos >= len(raw) {
			return nil, errors.New("truncated tool body flags")
		}
		flags := raw[pos]
		pos++
		if summary, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if rawArgs, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if output, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		if errText, pos, err = readLengthPrefixedString(raw, pos); err != nil {
			return nil, err
		}
		var secretFile *domain.SecretFileRef
		if flags&toolBodyFlagHasSecretFile != 0 {
			sfLen, n := binary.Uvarint(raw[pos:])
			if n <= 0 || sfLen > uint64(len(raw)-pos-n) {
				return nil, errors.New("invalid tool body secretFile length")
			}
			pos += n
			var sf domain.SecretFileRef
			if err := json.Unmarshal(raw[pos:pos+int(sfLen)], &sf); err != nil {
				return nil, fmt.Errorf("decode tool body secretFile: %w", err)
			}
			pos += int(sfLen)
			secretFile = &sf
		}

		records[i] = toolBodyRecord{
			Seq:             seq,
			StreamID:        streamID,
			TurnID:          turnID,
			ToolCallID:      toolCallID,
			Category:        domain.ToolCallCategory(cat),
			Status:          domain.ToolCallStatus(status),
			Summary:         summary,
			RawArguments:    rawArgs,
			Output:          output,
			OutputTruncated: flags&toolBodyFlagTruncated != 0,
			OutputPruned:    flags&toolBodyFlagPruned != 0,
			Error:           errText,
			SecretFile:      secretFile,
		}
	}
	if pos != len(raw) {
		return nil, errors.New("trailing bytes in tool body chunk payload")
	}
	return records, nil
}

func packToolBodyChunks(records []toolBodyRecord, initialFromSeq int64, tier int) ([]persistedToolBodyChunk, error) {
	if len(records) == 0 {
		return nil, nil
	}
	slices.SortFunc(records, func(a, b toolBodyRecord) int {
		if c := cmp.Compare(a.Seq, b.Seq); c != 0 {
			return c
		}
		if c := cmp.Compare(a.StreamID, b.StreamID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.TurnID, b.TurnID); c != 0 {
			return c
		}
		return cmp.Compare(a.ToolCallID, b.ToolCallID)
	})

	var (
		chunks   []persistedToolBodyChunk
		cur      []toolBodyRecord
		curBytes int
		fromSeq  = initialFromSeq
	)
	flush := func() error {
		if len(cur) == 0 {
			return nil
		}
		blockSeq := cur[len(cur)-1].Seq
		hashes, compressed, err := encodeToolBodyBlock(cur)
		if err != nil {
			return err
		}
		chunks = append(chunks, persistedToolBodyChunk{
			blockSeq:      blockSeq,
			fromSeq:       fromSeq,
			formatVersion: toolBodyChunkFormatVersion,
			tier:          tier,
			keyHashes:     hashes,
			payloadZstd:   compressed,
		})
		fromSeq = blockSeq
		cur = nil
		curBytes = 0
		return nil
	}

	for _, rec := range records {
		est := rec.estimatedBytes()
		if len(cur) > 0 && curBytes+est > toolBodyChunkTargetBytes {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		cur = append(cur, rec)
		curBytes += est
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return chunks, nil
}

func coldCompactToolBodyRecord(rec toolBodyRecord) toolBodyRecord {
	if rec.Category == domain.ToolCallCategoryEdit ||
		rec.Category == domain.ToolCallCategoryWrite ||
		rec.Status == domain.ToolCallStatusFailed ||
		rec.Error != "" ||
		rec.SecretFile != nil {
		return rec
	}

	rec.Summary, _ = clipUTF8Bytes(rec.Summary, coldArchiveMaxSummaryBytes)
	if len(rec.RawArguments) > coldArchiveMaxArgsBytes {
		rec.RawArguments = trimHeadTailUTF8(rec.RawArguments, coldArchiveHeadBytes, coldArchiveTailBytes, coldArchiveArgsTrimMarker)
	}

	if rec.Category == domain.ToolCallCategoryRead {
		if rec.Output != "" || rec.OutputTruncated {
			rec.Output = ""
			rec.OutputTruncated = false
			rec.OutputPruned = true
		}
		return rec
	}

	if len(rec.Output) > coldArchiveMaxOutputBytes {
		rec.Output = trimHeadTailUTF8(rec.Output, coldArchiveHeadBytes, coldArchiveTailBytes, coldArchiveTrimMarker)
		rec.OutputTruncated = true
	}
	return rec
}

func trimHeadTailUTF8(s string, headBytes, tailBytes int, marker string) string {
	if len(s) <= headBytes+tailBytes {
		return s
	}
	head, _ := clipUTF8Bytes(s, headBytes)
	tailStart := len(s) - tailBytes
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	return head + marker + s[tailStart:]
}

func redactToolBodyRecord(rec toolBodyRecord) toolBodyRecord {
	return toolBodyRecord{
		Seq:        rec.Seq,
		StreamID:   rec.StreamID,
		TurnID:     rec.TurnID,
		ToolCallID: rec.ToolCallID,
		Category:   rec.Category,
		Status:     rec.Status,
		SecretFile: rec.SecretFile,
	}
}

func lookupToolBodyInChunksTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, streamID, turnID, toolCallID string,
) (toolBodyRecord, bool, error) {
	targetHash := toolBodyKeyHash(streamID, turnID, toolCallID)
	rows, err := tx.QueryContext(ctx, `
SELECT block_seq, format_version, key_hashes
FROM session_tool_body_chunks
WHERE session_id = ?
ORDER BY block_seq ASC`, sessionID)
	if err != nil {
		return toolBodyRecord{}, false, err
	}
	type candidate struct {
		blockSeq      int64
		formatVersion int
	}
	var matches []candidate
	for rows.Next() {
		var (
			blockSeq  int64
			fmtVer    int
			keyHashes []byte
		)
		if scanErr := rows.Scan(&blockSeq, &fmtVer, &keyHashes); scanErr != nil {
			_ = rows.Close()
			return toolBodyRecord{}, false, scanErr
		}
		if keyHashesContain(keyHashes, targetHash) {
			matches = append(matches, candidate{blockSeq: blockSeq, formatVersion: fmtVer})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return toolBodyRecord{}, false, err
	}
	if err := rows.Close(); err != nil {
		return toolBodyRecord{}, false, err
	}

	var (
		merged toolBodyRecord
		found  bool
	)
	for _, cand := range matches {
		var payload []byte
		if err := tx.QueryRowContext(ctx, `
SELECT payload_zstd
FROM session_tool_body_chunks
WHERE session_id = ? AND block_seq = ?`, sessionID, cand.blockSeq).Scan(&payload); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return toolBodyRecord{}, false, err
		}
		records, err := decodeToolBodyBlock(cand.formatVersion, payload)
		if err != nil {
			return toolBodyRecord{}, false, err
		}
		for i := range records {
			r := &records[i]
			if r.StreamID != streamID || r.TurnID != turnID || r.ToolCallID != toolCallID {
				continue
			}
			if !found {
				merged = *r
				found = true
			} else {
				mergeToolBodyRecord(&merged, r)
			}
		}
	}
	return merged, found, nil
}

func loadToolBodiesMapTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID string,
	afterSeq int64,
) (map[historyToolKey]toolBodyRecord, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT format_version, payload_zstd
FROM session_tool_body_chunks
WHERE session_id = ? AND block_seq > ?
ORDER BY block_seq ASC`, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out map[historyToolKey]toolBodyRecord
	for rows.Next() {
		var (
			fmtVer  int
			payload []byte
		)
		if scanErr := rows.Scan(&fmtVer, &payload); scanErr != nil {
			return nil, scanErr
		}
		records, err := decodeToolBodyBlock(fmtVer, payload)
		if err != nil {
			return nil, err
		}
		if out == nil && len(records) > 0 {
			out = make(map[historyToolKey]toolBodyRecord, len(records))
		}
		for i := range records {
			r := records[i]
			k := r.key()
			if existing, ok := out[k]; ok {
				mergeToolBodyRecord(&existing, &r)
				out[k] = existing
			} else {
				out[k] = r
			}
		}
	}
	return out, rows.Err()
}

// loadToolBodiesForKeysTx loads only the tool-body blocks whose key_hashes
// match at least one requested tool key, avoiding O(chunks * body_blocks)
// decompression during non-deferred chunked history reads.
func loadToolBodiesForKeysTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID string,
	keys []historyToolKey,
) (map[historyToolKey]toolBodyRecord, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	want := make(map[historyToolKey]struct{}, len(keys))
	hashes := make([]uint64, 0, len(keys))
	for _, k := range keys {
		if _, dup := want[k]; dup {
			continue
		}
		want[k] = struct{}{}
		hashes = append(hashes, toolBodyKeyHash(k.streamID, k.turnID, k.toolCallID))
	}
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)

	rows, err := tx.QueryContext(ctx, `
SELECT block_seq, format_version, key_hashes
FROM session_tool_body_chunks
WHERE session_id = ?
ORDER BY block_seq ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		blockSeq int64
		fmtVer   int
	}
	var matches []candidate
	for rows.Next() {
		var (
			blockSeq  int64
			fmtVer    int
			keyHashes []byte
		)
		if scanErr := rows.Scan(&blockSeq, &fmtVer, &keyHashes); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		for _, h := range hashes {
			if keyHashesContain(keyHashes, h) {
				matches = append(matches, candidate{blockSeq: blockSeq, fmtVer: fmtVer})
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, nil
	}

	out := make(map[historyToolKey]toolBodyRecord, len(want))
	for _, cand := range matches {
		var payload []byte
		if err := tx.QueryRowContext(ctx, `
SELECT payload_zstd FROM session_tool_body_chunks WHERE session_id = ? AND block_seq = ?`,
			sessionID, cand.blockSeq,
		).Scan(&payload); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		records, err := decodeToolBodyBlock(cand.fmtVer, payload)
		if err != nil {
			return nil, err
		}
		for i := range records {
			r := records[i]
			k := r.key()
			if _, ok := want[k]; !ok {
				continue
			}
			if existing, ok := out[k]; ok {
				mergeToolBodyRecord(&existing, &r)
				out[k] = existing
			} else {
				out[k] = r
			}
		}
	}
	return out, nil
}

func hydrateToolCallEvent(ev domain.StreamEvent, bodies map[historyToolKey]toolBodyRecord, secrets secretProjectionState) (domain.StreamEvent, error) {
	if ev.Kind != domain.StreamEventKindToolCall || len(bodies) == 0 {
		return ev, nil
	}
	var p domain.ToolCallEventPayload
	if err := json.Unmarshal(ev.PayloadJSON, &p); err != nil {
		return ev, nil
	}
	if !p.DetailsDeferred || p.ToolCallID == "" {
		return ev, nil
	}
	if secrets.isToolCallSecret(ev.StreamID, ev.TurnID, p) {
		redacted, err := marshalRedactedToolCallPayload(p)
		if err != nil {
			return domain.StreamEvent{}, err
		}
		ev.PayloadJSON = redacted
		ev.NormalizedPayload = false
		return ev, nil
	}
	body, ok := bodies[historyToolKey{streamID: ev.StreamID, turnID: ev.TurnID, toolCallID: p.ToolCallID}]
	if !ok {
		return ev, nil
	}
	if body.Summary != "" {
		p.Summary = body.Summary
	}
	if body.RawArguments != "" {
		p.RawArguments = body.RawArguments
	}
	if body.Output != "" {
		p.Output = body.Output
		p.OutputTruncated = body.OutputTruncated
	} else if body.OutputTruncated {
		p.OutputTruncated = true
	}
	if body.Error != "" {
		p.Error = body.Error
	}
	if body.SecretFile != nil && p.SecretFile == nil {
		cp := *body.SecretFile
		p.SecretFile = &cp
	}
	p.DetailsDeferred = false
	p.Kind = domain.StreamEventKindToolCall
	raw, err := json.Marshal(p)
	if err != nil {
		return domain.StreamEvent{}, err
	}
	ev.PayloadJSON = raw
	ev.NormalizedPayload = len(p.ChildOutcomes) == 0 && p.SecretFile == nil
	return ev, nil
}
