package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const maxBatchPathspecs = 80

var (
	diffGitPrefix      = []byte("diff --git ")
	hunkHeaderPrefix   = []byte("@@ ")
	binaryFilesPrefix  = []byte("Binary files ")
	binaryDifferSuffix = []byte(" differ")
	gitBinaryPatchLine = []byte("GIT binary patch")
)

func diffStatusFromCode(code byte) domain.DiffFileStatus {
	switch code {
	case 'A':
		return domain.DiffFileStatusAdded
	case 'D':
		return domain.DiffFileStatusDeleted
	case 'R', 'C':
		return domain.DiffFileStatusRenamed
	default:
		return domain.DiffFileStatusModified
	}
}

func parseTrackedPatch(
	projectName string,
	staged bool,
	entry diffNameStatusEntry,
	raw string,
	rawTruncated bool,
	maxPatchBytes int,
) (domain.DiffFile, bool) {
	patchStart := 0
	if !strings.HasPrefix(raw, "diff --git ") {
		patchStart = strings.Index(raw, "\ndiff --git ") + 1
		if patchStart == 0 {
			if !rawTruncated {
				return domain.DiffFile{}, false
			}
			patchStart = len(raw)
		}
	}

	// The NUL-delimited name/status command provides paths and change kind.
	// The patch's paths can contain Git quoting and its type changes span
	// separate deletion and addition sections.
	df := domain.DiffFile{
		ProjectName: projectName,
		Path:        entry.path,
		OldPath:     entry.oldPath,
		Status:      diffStatusFromCode(entry.status),
		Staged:      staged,
		Truncated:   rawTruncated,
	}
	patch := raw[patchStart:]
	if rawTruncated {
		patch = string(trimIncompleteTrailingUTF8([]byte(patch)))
	}
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			df.Additions++
		case inHunk && strings.HasPrefix(line, "-"):
			df.Deletions++
		case !inHunk && ((strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ")) || line == "GIT binary patch"):
			df.Binary = true
		}
	}
	if !df.Binary {
		var truncated bool
		df.Patch, truncated = truncatePatchString(patch, maxPatchBytes)
		df.Truncated = df.Truncated || truncated
	}
	return df, true
}

type batchDiffSpec struct {
	op            string
	projectName   string
	staged        bool
	baseArgs      []string
	decorateFile  func(entry diffNameStatusEntry, df *domain.DiffFile)
	fetchFallback func(ctx context.Context, entry diffNameStatusEntry, gitOutLimit int) (domain.DiffFile, bool, error)
}

func isBatchSafeEntry(entry diffNameStatusEntry) bool {
	switch entry.status {
	case 'A', 'D', 'M', 'R', 'C':
	default:
		return false
	}
	if !isBatchSafePath(entry.path) {
		return false
	}
	if entry.oldPath != "" && !isBatchSafePath(entry.oldPath) {
		return false
	}
	return true
}

// isBatchSafePath rejects characters that Git quotes even with core.quotepath=false
// (control bytes, double quotes, and backslashes) so diff --git headers match literally.
func isBatchSafePath(p string) bool {
	if p == "" {
		return false
	}
	for idx := 0; idx < len(p); idx++ {
		c := p[idx]
		if c < 0x20 || c == 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func entryPathspecCount(entry diffNameStatusEntry) int {
	if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" && entry.oldPath != entry.path {
		return 2
	}
	return 1
}

func expectedDiffHeader(entry diffNameStatusEntry) string {
	left := entry.path
	if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" {
		left = entry.oldPath
	}
	return "diff --git a/" + left + " b/" + entry.path
}

func (i *Inspector) isEntryProtected(canonicalPath string, entry diffNameStatusEntry) bool {
	return i.isProtectedRootRel(canonicalPath, filepath.FromSlash(entry.path)) ||
		(entry.oldPath != "" && i.isProtectedRootRel(canonicalPath, filepath.FromSlash(entry.oldPath)))
}

type batchSectionBuilder struct {
	active         bool
	batchIdx       int
	entry          diffNameStatusEntry
	inHunk         bool
	binary         bool
	additions      int
	deletions      int
	patchBuf       bytes.Buffer
	patchTruncated bool
}

func (b *batchSectionBuilder) reset(batchIdx int, entry diffNameStatusEntry) {
	b.active = true
	b.batchIdx = batchIdx
	b.entry = entry
	b.inHunk = false
	b.binary = false
	b.additions = 0
	b.deletions = 0
	b.patchBuf.Reset()
	b.patchTruncated = false
}

func (b *batchSectionBuilder) inspectLineStart(frag []byte) {
	if !b.inHunk {
		if bytes.HasPrefix(frag, hunkHeaderPrefix) {
			b.inHunk = true
			return
		}
		line := bytes.TrimSuffix(frag, []byte{'\n'})
		if (bytes.HasPrefix(line, binaryFilesPrefix) && bytes.HasSuffix(line, binaryDifferSuffix)) ||
			bytes.Equal(line, gitBinaryPatchLine) {
			b.binary = true
		}
		return
	}
	switch frag[0] {
	case '+':
		b.additions++
	case '-':
		b.deletions++
	}
}

func (b *batchSectionBuilder) appendFragment(frag []byte, maxPatchBytes int) {
	if b.binary || len(frag) == 0 {
		return
	}
	if maxPatchBytes <= 0 {
		_, _ = b.patchBuf.Write(frag)
		return
	}
	remaining := maxPatchBytes - b.patchBuf.Len()
	if remaining <= 0 {
		b.patchTruncated = true
		return
	}
	if len(frag) <= remaining {
		_, _ = b.patchBuf.Write(frag)
		return
	}
	_, _ = b.patchBuf.Write(frag[:remaining])
	b.patchTruncated = true
}

func (b *batchSectionBuilder) build(spec batchDiffSpec) domain.DiffFile {
	df := domain.DiffFile{
		ProjectName: spec.projectName,
		Path:        b.entry.path,
		OldPath:     b.entry.oldPath,
		Status:      diffStatusFromCode(b.entry.status),
		Staged:      spec.staged,
		Binary:      b.binary,
		Additions:   b.additions,
		Deletions:   b.deletions,
	}
	if !df.Binary {
		if b.patchTruncated {
			df.Patch = string(trimIncompleteTrailingUTF8(b.patchBuf.Bytes()))
			df.Truncated = true
		} else {
			df.Patch = b.patchBuf.String()
		}
	}
	if spec.decorateFile != nil {
		spec.decorateFile(b.entry, &df)
	}
	return df
}

func (i *Inspector) collectEntriesDiffStreaming(
	ctx context.Context,
	vp *verifiedProject,
	entries []diffNameStatusEntry,
	spec batchDiffSpec,
	pag *diffPaginator,
) error {
	for idx := 0; idx < len(entries); {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := entries[idx]
		if i.isEntryProtected(vp.canonicalPath, entry) {
			idx++
			continue
		}
		decision := pag.classifyNext()
		if decision < 0 {
			idx++
			continue
		}
		if decision > 0 {
			return nil
		}

		if !isBatchSafeEntry(entry) {
			idx++
			df, ok, err := spec.fetchFallback(ctx, entry, i.singleFileGitOutLimit(pag))
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if pag.addLoaded(df) {
				return nil
			}
			continue
		}

		slotsLeft := pag.limit - len(pag.page)
		batchCap := min(slotsLeft, maxBatchPathspecs)
		batch := make([]diffNameStatusEntry, 0, batchCap)
		batchHeaders := make(map[string]struct{}, batchCap)
		pathspecCount := 0
		for idx < len(entries) && len(batch) < slotsLeft {
			cand := entries[idx]
			if i.isEntryProtected(vp.canonicalPath, cand) {
				idx++
				continue
			}
			if !isBatchSafeEntry(cand) {
				break
			}
			psCount := entryPathspecCount(cand)
			if pathspecCount > 0 && pathspecCount+psCount > maxBatchPathspecs {
				break
			}
			hdr := expectedDiffHeader(cand)
			if _, dup := batchHeaders[hdr]; dup {
				break
			}
			batchHeaders[hdr] = struct{}{}
			batch = append(batch, cand)
			pathspecCount += psCount
			idx++
		}

		if len(batch) == 1 {
			df, ok, err := spec.fetchFallback(ctx, batch[0], i.singleFileGitOutLimit(pag))
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if pag.addLoaded(df) {
				return nil
			}
			continue
		}

		if err := i.streamBatchedDiff(ctx, vp, batch, spec, pag); err != nil {
			return err
		}
		if pag.done() {
			return nil
		}
	}
	return nil
}

func (i *Inspector) streamBatchedDiff(
	ctx context.Context,
	vp *verifiedProject,
	batch []diffNameStatusEntry,
	spec batchDiffSpec,
	pag *diffPaginator,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := vp.verifyUnchanged(); err != nil {
		return err
	}

	args := make([]string, 0, len(spec.baseArgs)+1+len(batch)*2)
	args = append(args, spec.baseArgs...)
	args = append(args, "--")

	seenPS := make(map[string]struct{}, len(batch)*2)
	addPS := func(p string) {
		if p == "" {
			return
		}
		if _, dup := seenPS[p]; dup {
			return
		}
		seenPS[p] = struct{}{}
		args = append(args, ":(literal)"+p)
	}
	expected := make(map[string]int, len(batch))
	for idx, entry := range batch {
		expected[expectedDiffHeader(entry)] = idx
		if (entry.status == 'R' || entry.status == 'C') && entry.oldPath != "" && entry.oldPath != entry.path {
			addPS(entry.oldPath)
			addPS(entry.path)
		} else {
			addPS(entry.path)
		}
	}

	timeout := i.gitTimeout
	if timeout <= 0 {
		timeout = DefaultGitTimeout
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, err := i.prepareGitCommand(cmdCtx, vp, args)
	if err != nil {
		return err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("git stdout pipe: %w", err)
	}
	stderrBuf := &limitedWriter{limit: maxGitStderrBytes}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git: %w", err)
	}

	maxPatchBytes := i.maxFilePatchBytes
	maxReadyBytes := max(i.maxDiffBytes, DefaultMaxFilePatchBytes*4)
	matched := make([]bool, len(batch))
	ready := make(map[int]domain.DiffFile)
	readyBytes := 0
	nextIdx := 0
	stoppedEarly := false
	var cur batchSectionBuilder

	finishSection := func() {
		if !cur.active {
			return
		}
		idx := cur.batchIdx
		df := cur.build(spec)
		cur.active = false
		cur.patchBuf.Reset()

		if idx == nextIdx {
			matched[idx] = true
			if pag.addLoaded(df) {
				stoppedEarly = true
				return
			}
			nextIdx++
			for !stoppedEarly && nextIdx < len(batch) {
				buffered, ok := ready[nextIdx]
				if !ok {
					break
				}
				delete(ready, nextIdx)
				readyBytes -= len(buffered.Patch)
				if pag.addLoaded(buffered) {
					stoppedEarly = true
					return
				}
				nextIdx++
			}
			return
		}
		if idx > nextIdx && readyBytes+len(df.Patch) <= maxReadyBytes {
			matched[idx] = true
			ready[idx] = df
			readyBytes += len(df.Patch)
		}
	}

	br := bufio.NewReaderSize(stdoutPipe, 64<<10)
	var readErr error
	atLineStart := true
	for !stoppedEarly {
		frag, rErr := br.ReadSlice('\n')
		isErrBufferFull := errors.Is(rErr, bufio.ErrBufferFull)
		isEOF := errors.Is(rErr, io.EOF)

		if len(frag) > 0 {
			if atLineStart && bytes.HasPrefix(frag, diffGitPrefix) {
				var headerBytes []byte
				if isErrBufferFull {
					headerBytes = append(headerBytes, frag...)
					for isErrBufferFull {
						more, moreErr := br.ReadSlice('\n')
						headerBytes = append(headerBytes, more...)
						rErr = moreErr
						isErrBufferFull = errors.Is(rErr, bufio.ErrBufferFull)
						isEOF = errors.Is(rErr, io.EOF)
						if rErr != nil && !isErrBufferFull && !isEOF {
							break
						}
					}
				} else {
					headerBytes = frag
				}

				finishSection()
				if stoppedEarly {
					break
				}

				headerLine := string(bytes.TrimRight(headerBytes, "\r\n"))
				if batchIdx, ok := expected[headerLine]; ok && !matched[batchIdx] {
					cur.reset(batchIdx, batch[batchIdx])
					cur.appendFragment(headerBytes, maxPatchBytes)
				} else {
					cur.active = false
				}

				atLineStart = !isErrBufferFull
				if rErr != nil && !isErrBufferFull {
					if !isEOF {
						readErr = rErr
					}
					break
				}
				continue
			}

			if cur.active {
				if atLineStart {
					cur.inspectLineStart(frag)
				}
				cur.appendFragment(frag, maxPatchBytes)
			}
			atLineStart = !isErrBufferFull
		}

		if rErr != nil {
			if isErrBufferFull {
				continue
			}
			if !isEOF {
				readErr = rErr
			}
			break
		}
	}
	if !stoppedEarly {
		finishSection()
	}

	if stoppedEarly {
		_ = stdoutPipe.Close()
		cancel()
	}

	waitErr := cmd.Wait()
	if postErr := vp.verifyUnchanged(); postErr != nil {
		return postErr
	}

	if stoppedEarly {
		return nil
	}
	if readErr != nil {
		return readErr
	}
	if waitErr != nil {
		res := gitRunResult{
			stderr: strings.TrimSpace(stderrBuf.buf.String()),
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("git command timed out after %s: %w", timeout, context.DeadlineExceeded)
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.exitCode = exitErr.ExitCode()
		}
		return wrapGitError(spec.op, res, waitErr)
	}

	for j := nextIdx; j < len(batch); j++ {
		if pag.done() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if df, ok := ready[j]; ok {
			if pag.addLoaded(df) {
				return nil
			}
			continue
		}
		if matched[j] {
			continue
		}
		df, ok, err := spec.fetchFallback(ctx, batch[j], i.singleFileGitOutLimit(pag))
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if pag.addLoaded(df) {
			return nil
		}
	}
	return nil
}
