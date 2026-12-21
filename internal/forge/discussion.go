package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Read all three feeds together, including replies on outdated lines. The
// metadata-only review query remains separate from these opt-in watches.
const ghDiscussionQuery = `query($owner:String!, $repo:String!, $number:Int!) {
 viewer { login }
 repo: repository(owner:$owner,name:$repo) {
  path: nameWithOwner
  item: pullRequest(number:$number) {
   number head: headRefOid state
   comments(first:100) {
    pageInfo { hasNextPage }
    nodes { id author { login } body createdAt }
   }
   reviews(first:100) {
    pageInfo { hasNextPage }
    nodes { id author { login } state body createdAt: submittedAt }
   }
   reviewThreads(first:100) {
    pageInfo { hasNextPage }
    nodes { comments(first:100) {
     pageInfo { hasNextPage }
     nodes { id author { login } state body createdAt path }
    } }
   }
  }
 }
}`

// GitLab returns both standalone notes and replies through the same connection.
const glDiscussionQuery = `query($repo:ID!, $number:String!) {
 viewer: currentUser { login: username }
 repo: project(fullPath:$repo) {
  path: fullPath
  item: mergeRequest(iid:$number) {
   iid head: diffHeadSha state
   comments: notes(first:100) {
    pageInfo { hasNextPage }
    nodes {
     id author { login: username } body createdAt position { filePath }
     system systemNoteMetadata { action }
    }
   }
  }
 }
}`

var errDiscussion = errors.New("could not read complete discussion")

type discussionPage[T any] struct {
	PageInfo struct{ HasNextPage *bool }
	Nodes    []T
}

func (p discussionPage[T]) complete() bool {
	return p.Nodes != nil && p.PageInfo.HasNextPage != nil && !*p.PageInfo.HasNextPage
}

type discussionNote struct {
	ID, State, Path    string
	System             bool
	Position           struct{ FilePath string }
	SystemNoteMetadata struct{ Action string }
	Author             reviewAuthor
	Body               *string
	CreatedAt          *time.Time
}

type discussionResponse struct {
	Errors []json.RawMessage
	Data   struct {
		Viewer reviewAuthor
		Repo   struct {
			Path string
			Item struct {
				Number            int
				IID, Head, State  string
				Comments, Reviews discussionPage[discussionNote]
				ReviewThreads     discussionPage[struct {
					Comments discussionPage[discussionNote]
				}]
			}
		}
	}
}

func (c *Client) DiscussionSnapshot(ctx context.Context, target domain.ChangeRequest) (domain.SourceSnapshot, error) {
	var empty domain.SourceSnapshot
	cfg, gen := c.snapshotConfig()
	if target.Source != domain.ChangeRequestSourceManual || target.Number <= 0 || !c.IsTrustedHost(target.Provider, target.Host) {
		return empty, errDiscussion
	}
	host, err := domain.NormalizeForgeHost(target.Provider, target.Host)
	if err != nil || host != target.Host || target.RepoPath == "" {
		return empty, errDiscussion
	}
	args := []string{"api", "graphql", "--hostname", host}
	switch target.Provider {
	case domain.ForgeProviderGitHub:
		owner, repo, number, ok := domain.ReviewTarget(fmt.Sprintf("https://%s/%s/pull/%d", host, target.RepoPath, target.Number))
		if !ok {
			return empty, errDiscussion
		}
		args = append(args, "-f", "query="+ghDiscussionQuery, "-f", "owner="+owner, "-f", "repo="+repo, "-F", "number="+number)
	case domain.ForgeProviderGitLab:
		args = append(args, "-f", "query="+glDiscussionQuery, "-f", "repo="+target.RepoPath, "-f", "number="+strconv.Itoa(target.Number))
	default:
		return empty, errDiscussion
	}
	bin, err := c.runner.LookPath(providerBinaryFromConfig(cfg, target.Provider))
	if err != nil {
		return empty, errDiscussion
	}
	ctx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()
	res := c.runner.Run(ctx, ExecRequest{Binary: bin, Args: args, Env: buildEnvFromConfig(cfg, target.Provider)})
	_, current := c.snapshotConfig()
	if ctx.Err() != nil || current != gen {
		return empty, errDiscussion
	}
	if res.Err != nil || res.ExitCode != 0 {
		if looksLikeQueryAuthError(strings.ToLower(combinedOutput(res))) {
			c.expireStatusCache(gen)
		}
		return empty, errDiscussion
	}
	var reply discussionResponse
	if len(res.Stdout) >= maxCLIOutputBytes || json.Unmarshal(res.Stdout, &reply) != nil || len(reply.Errors) > 0 {
		return empty, errDiscussion
	}
	return reply.snapshot(target)
}

func (r discussionResponse) snapshot(target domain.ChangeRequest) (domain.SourceSnapshot, error) {
	var empty domain.SourceSnapshot
	item := r.Data.Repo.Item
	if r.Data.Viewer.Login == "" || !strings.EqualFold(r.Data.Repo.Path, target.RepoPath) {
		return empty, errDiscussion
	}
	if target.Provider == domain.ForgeProviderGitLab {
		if item.IID != strconv.Itoa(target.Number) {
			return empty, errDiscussion
		}
	} else if item.Number != target.Number {
		return empty, errDiscussion
	}
	switch item.State {
	case "MERGED", "CLOSED", "merged", "closed":
		return domain.SourceSnapshot{Closed: true, Head: item.Head}, nil
	case "OPEN", "opened":
	default:
		return empty, errDiscussion
	}
	if !reviewSHA.MatchString(item.Head) || !item.Comments.complete() {
		return empty, errDiscussion
	}
	notes := item.Comments.Nodes
	if target.Provider == domain.ForgeProviderGitHub {
		if !item.Reviews.complete() || !item.ReviewThreads.complete() {
			return empty, errDiscussion
		}
		notes = append(notes, item.Reviews.Nodes...)
		for _, thread := range item.ReviewThreads.Nodes {
			if !thread.Comments.complete() {
				return empty, errDiscussion
			}
			notes = append(notes, thread.Comments.Nodes...)
		}
	}
	out := domain.SourceSnapshot{Head: item.Head, Text: map[string]string{}}
	seen := map[string]bool{}
	for _, n := range notes {
		if n.State == "PENDING" {
			continue
		}
		if n.ID == "" || len(n.ID) > 256 || seen[n.ID] {
			return empty, errDiscussion
		}
		seen[n.ID] = true
		out.Published = append(out.Published, n.ID)
		if strings.EqualFold(n.Author.Login, r.Data.Viewer.Login) || n.State == "DISMISSED" {
			continue
		}
		if n.System {
			switch n.SystemNoteMetadata.Action {
			case "approved":
				n.State = "APPROVED"
			case "unapproved":
				n.State = "UNAPPROVED"
			case "requested_changes":
				n.State = "CHANGES_REQUESTED"
			case "reviewed":
				n.State = "COMMENTED"
			default:
				continue
			}
		}
		if n.Path == "" {
			n.Path = n.Position.FilePath
		}
		if n.CreatedAt == nil || n.Body == nil {
			return empty, errDiscussion
		}
		if n.State == "" || n.State == "SUBMITTED" {
			n.State = "COMMENTED"
		}
		out.Versions = append(out.Versions, domain.ScheduleVersion{ID: n.ID, State: n.State, SubmittedAt: n.CreatedAt})
		out.Text[n.ID] = strings.TrimSpace(strings.Join([]string{n.Author.Login, n.State, n.Path}, " ")) + "\n" + *n.Body
	}
	slices.SortStableFunc(out.Versions, func(a, b domain.ScheduleVersion) int { return a.SubmittedAt.Compare(*b.SubmittedAt) })
	return out, nil
}
