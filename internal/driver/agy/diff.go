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
func formatCompactUnifiedDiff(path, oldText, newText string) string {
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
		return ""
	}

	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]

	ops := make([]diffOp, 0, len(oldLines)+len(newLines))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: oldLines[i]})
	}
	ops = append(ops, diffMiddleLines(oldMid, newMid)...)
	for i := len(oldLines) - suffix; i < len(oldLines); i++ {
		ops = append(ops, diffOp{kind: diffOpEqual, line: oldLines[i]})
	}

	return renderUnifiedHunks(path, ops, diffContextLines)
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
	// Bound worst-case DP table size on massive rewrites.
	if m*n > maxDiffMatrixCells {
		out := make([]diffOp, 0, min(m, maxFallbackDiffLine)+min(n, maxFallbackDiffLine))
		for _, l := range oldMid[:min(m, maxFallbackDiffLine)] {
			out = append(out, diffOp{kind: diffOpDelete, line: l})
		}
		for _, l := range newMid[:min(n, maxFallbackDiffLine)] {
			out = append(out, diffOp{kind: diffOpInsert, line: l})
		}
		return out
	}

	width := n + 1
	dp := make([]int, (m+1)*width)
	for i := m - 1; i >= 0; i-- {
		row := i * width
		nextRow := (i + 1) * width
		for j := n - 1; j >= 0; j-- {
			if oldMid[i] == newMid[j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	out := make([]diffOp, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		if oldMid[i] == newMid[j] {
			out = append(out, diffOp{kind: diffOpEqual, line: oldMid[i]})
			i++
			j++
		} else if dp[(i+1)*width+j] >= dp[i*width+j+1] {
			out = append(out, diffOp{kind: diffOpDelete, line: oldMid[i]})
			i++
		} else {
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
