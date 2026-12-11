package agy

import (
	"fmt"
	"strings"
)

const (
	diffContextLines    = 3
	maxDiffMatrixCells  = 400_000
	maxFallbackDiffLine = 120
)

type diffOpKind uint8

const (
	diffOpEqual diffOpKind = iota
	diffOpDelete
	diffOpInsert
)

type diffOp struct {
	kind diffOpKind
	line string
}

// formatCompactUnifiedDiff turns ACP diff blocks (full oldText/newText) into a
// compact unified diff with +/-3 lines of context so tool_call outputs stay
// scannable and do not blow through maxToolOutputBytes on unchanged imports.
// The second return value reports whether the diff was truncated due to size.
func formatCompactUnifiedDiff(path, oldText, newText string) (string, bool) {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)

	// Trim identical prefix and suffix before running LCS so single-hunk edits
	// in large files stay O(changed^2) instead of O(file^2).
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	if prefix == len(oldLines) && prefix == len(newLines) {
		return "", false
	}

	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]

	// Bound worst-case DP table size on massive rewrites without skewing line
	// numbers or gluing non-adjacent trailing context after truncated midlines.
	if len(oldMid)*len(newMid) > maxDiffMatrixCells {
		return renderTruncatedRewriteDiff(path, oldLines[:prefix], oldMid, newMid), true
	}

	ops := make([]diffOp, 0, len(oldLines)+len(newLines))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: oldLines[i]})
	}
	ops = append(ops, diffMiddleLines(oldMid, newMid)...)
	for i := len(oldLines) - suffix; i < len(oldLines); i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: oldLines[i]})
	}

	return renderUnifiedHunks(path, ops, diffContextLines), false
}

func renderTruncatedRewriteDiff(path string, prefixLines, oldMid, newMid []string) string {
	ctxStart := max(0, len(prefixLines)-diffContextLines)
	leadCtx := prefixLines[ctxStart:]

	oStart := ctxStart + 1
	nStart := ctxStart + 1
	oCount := len(leadCtx) + len(oldMid)
	nCount := len(leadCtx) + len(newMid)
	if oCount == 0 {
		oStart = 0
	}
	if nCount == 0 {
		nStart = 0
	}

	displayPath := strings.TrimSpace(path)
	if displayPath == "" {
		displayPath = "file"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", displayPath, displayPath)
	fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", oStart, oCount, nStart, nCount)
	for _, l := range leadCtx {
		sb.WriteByte(' ')
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	oldLimit := min(len(oldMid), maxFallbackDiffLine)
	for _, l := range oldMid[:oldLimit] {
		sb.WriteByte('-')
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	if len(oldMid) > oldLimit {
		fmt.Fprintf(&sb, " ... (%d removed lines omitted)\n", len(oldMid)-oldLimit)
	}
	newLimit := min(len(newMid), maxFallbackDiffLine)
	for _, l := range newMid[:newLimit] {
		sb.WriteByte('+')
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	if len(newMid) > newLimit {
		fmt.Fprintf(&sb, " ... (%d added lines omitted)\n", len(newMid)-newLimit)
	}
	return strings.TrimRight(sb.String(), "\n")
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	normalized := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func diffMiddleLines(oldMid, newMid []string) []diffOp {
	m, n := len(oldMid), len(newMid)
	if m == 0 {
		out := make([]diffOp, 0, n)
		for _, l := range newMid {
			out = append(out, diffOp{kind: diffOpInsert, line: l})
		}
		return out
	}
	if n == 0 {
		out := make([]diffOp, 0, m)
		for _, l := range oldMid {
			out = append(out, diffOp{kind: diffOpDelete, line: l})
		}
		return out
	}

	width := n + 1
	dp := make([]int, (m+1)*width)
	for i := m - 1; i >= 0; i-- {
		row := i * width
		nextRow := (i + 1) * width
		for j := n - 1; j >= 0; j-- {
			switch {
			case oldMid[i] == newMid[j]:
				dp[row+j] = dp[nextRow+j+1] + 1
			case dp[nextRow+j] >= dp[row+j+1]:
				dp[row+j] = dp[nextRow+j]
			default:
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	out := make([]diffOp, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		switch {
		case oldMid[i] == newMid[j]:
			out = append(out, diffOp{kind: diffOpEqual, line: oldMid[i]})
			i++
			j++
		case dp[(i+1)*width+j] >= dp[i*width+j+1]:
			out = append(out, diffOp{kind: diffOpDelete, line: oldMid[i]})
			i++
		default:
			out = append(out, diffOp{kind: diffOpInsert, line: newMid[j]})
			j++
		}
	}
	for ; i < m; i++ {
		out = append(out, diffOp{kind: diffOpDelete, line: oldMid[i]})
	}
	for ; j < n; j++ {
		out = append(out, diffOp{kind: diffOpInsert, line: newMid[j]})
	}
	return out
}

func renderUnifiedHunks(path string, ops []diffOp, ctxLines int) string {
	type opSpan struct {
		start int
		end   int
	}
	var changed []opSpan
	for idx, op := range ops {
		if op.kind == diffOpEqual {
			continue
		}
		s := max(0, idx-ctxLines)
		e := min(len(ops), idx+ctxLines+1)
		if len(changed) > 0 && s <= changed[len(changed)-1].end {
			if e > changed[len(changed)-1].end {
				changed[len(changed)-1].end = e
			}
		} else {
			changed = append(changed, opSpan{start: s, end: e})
		}
	}
	if len(changed) == 0 {
		return ""
	}

	// Precompute 1-based old/new line numbers at each op index.
	oldPos := make([]int, len(ops)+1)
	newPos := make([]int, len(ops)+1)
	oLine, nLine := 1, 1
	for i, op := range ops {
		oldPos[i] = oLine
		newPos[i] = nLine
		switch op.kind {
		case diffOpEqual:
			oLine++
			nLine++
		case diffOpDelete:
			oLine++
		case diffOpInsert:
			nLine++
		}
	}
	oldPos[len(ops)] = oLine
	newPos[len(ops)] = nLine

	var sb strings.Builder
	displayPath := strings.TrimSpace(path)
	if displayPath == "" {
		displayPath = "file"
	}
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", displayPath, displayPath)
	for _, span := range changed {
		oCount := oldPos[span.end] - oldPos[span.start]
		nCount := newPos[span.end] - newPos[span.start]
		oStart := oldPos[span.start]
		nStart := newPos[span.start]
		if oCount == 0 {
			oStart = max(0, oStart-1)
		}
		if nCount == 0 {
			nStart = max(0, nStart-1)
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", oStart, oCount, nStart, nCount)
		for idx := span.start; idx < span.end; idx++ {
			op := ops[idx]
			switch op.kind {
			case diffOpEqual:
				sb.WriteByte(' ')
			case diffOpDelete:
				sb.WriteByte('-')
			case diffOpInsert:
				sb.WriteByte('+')
			}
			sb.WriteString(op.line)
			sb.WriteByte('\n')
		}
	}
	return strings.TrimSuffix(sb.String(), "\n")
}
