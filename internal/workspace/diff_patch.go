package workspace

import (
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
		Status:      domain.DiffFileStatusModified,
		Staged:      staged,
		Truncated:   rawTruncated,
	}
	switch entry.status {
	case 'A':
		df.Status = domain.DiffFileStatusAdded
	case 'D':
		df.Status = domain.DiffFileStatusDeleted
	case 'R', 'C':
		df.Status = domain.DiffFileStatusRenamed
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
