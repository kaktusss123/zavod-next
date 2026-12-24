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

// Read all three feeds together, including replies on outdated lines and head
// commit CI status checks. The metadata-only review query remains separate from
// these opt-in watches.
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
   commits(last: 1) {
    nodes {
     commit {
      oid
      statusCheckRollup {
       contexts(first: 100) {
        pageInfo { hasNextPage }
        nodes {
         __typename
         ... on CheckRun { id databaseId name status conclusion completedAt }
         ... on StatusContext { id context state createdAt }
        }
       }
      }
     }
    }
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
   headPipeline { id status finishedAt }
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

type ghStatusContextNode struct {
	TypeName    string     `json:"__typename"`
	ID          string     `json:"id"`
	DatabaseID  int64      `json:"databaseId"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	CompletedAt *time.Time `json:"completedAt"`
	Context     string     `json:"context"`
	State       string     `json:"state"`
	CreatedAt   *time.Time `json:"createdAt"`
}

type ghCommitNode struct {
	Commit struct {
		OID               string `json:"oid"`
		StatusCheckRollup *struct {
			Contexts discussionPage[ghStatusContextNode] `json:"contexts"`
		} `json:"statusCheckRollup"`
	} `json:"commit"`
}

type glPipeline struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	FinishedAt *time.Time `json:"finishedAt"`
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
				Commits struct {
					Nodes []ghCommitNode
				}
				HeadPipeline *glPipeline
			}
		}
	}
}

func (c *Client) DiscussionSnapshot(ctx context.Context, target domain.ChangeRequest) (domain.SourceSnapshot, error) {
	var empty domain.SourceSnapshot
	cfg, gen := c.snapshotConfig()
	if !target.Source.AllowsDiscussion() || target.Number <= 0 || !c.IsTrustedHost(target.Provider, target.Host) {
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
	if target.Provider == domain.ForgeProviderGitHub && len(item.Commits.Nodes) > 0 {
		headCommit := item.Commits.Nodes[0].Commit
		if strings.EqualFold(headCommit.OID, item.Head) && headCommit.StatusCheckRollup != nil {
			if !headCommit.StatusCheckRollup.Contexts.complete() {
				return empty, errDiscussion
			}
			for _, ctxNode := range headCommit.StatusCheckRollup.Contexts.Nodes {
				switch ctxNode.TypeName {
				case "CheckRun":
					if !strings.EqualFold(ctxNode.Status, "COMPLETED") {
						continue
					}
					conclusion := strings.ToUpper(ctxNode.Conclusion)
					switch conclusion {
					case "FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED":
					default:
						continue
					}
					var id string
					switch {
					case ctxNode.DatabaseID > 0:
						id = fmt.Sprintf("ci:gh:check:%d", ctxNode.DatabaseID)
					case ctxNode.ID != "":
						id = "ci:gh:check:" + ctxNode.ID
					default:
						return empty, errDiscussion
					}
					if len(id) > 256 {
						return empty, errDiscussion
					}
					if seen[id] {
						continue
					}
					seen[id] = true
					out.Published = append(out.Published, id)
					out.Versions = append(out.Versions, domain.ScheduleVersion{
						ID:          id,
						State:       domain.ScheduleVersionCIFailed,
						SubmittedAt: ctxNode.CompletedAt,
					})
					name := strings.TrimSpace(ctxNode.Name)
					if name == "" {
						name = id
					}
					out.Text[id] = fmt.Sprintf("CI_FAILED GitHub check %s (%s)", name, conclusion)
				case "StatusContext":
					state := strings.ToUpper(ctxNode.State)
					switch state {
					case "FAILURE", "ERROR":
					default:
						continue
					}
					if ctxNode.ID == "" {
						return empty, errDiscussion
					}
					id := "ci:gh:status:" + ctxNode.ID
					if len(id) > 256 {
						return empty, errDiscussion
					}
					if seen[id] {
						continue
					}
					seen[id] = true
					out.Published = append(out.Published, id)
					out.Versions = append(out.Versions, domain.ScheduleVersion{
						ID:          id,
						State:       domain.ScheduleVersionCIFailed,
						SubmittedAt: ctxNode.CreatedAt,
					})
					name := strings.TrimSpace(ctxNode.Context)
					if name == "" {
						name = id
					}
					out.Text[id] = fmt.Sprintf("CI_FAILED GitHub status %s (%s)", name, state)
				}
			}
		}
	}
	if target.Provider == domain.ForgeProviderGitLab {
		// MergeRequest.headPipeline is already scoped by GitLab to the current MR
		// (including Merged Results Pipelines / Merge Trains whose merge-commit SHA
		// differs from diffHeadSha). Seen deduplicates already-observed failures.
		if p := item.HeadPipeline; p != nil && strings.EqualFold(p.Status, "FAILED") {
			if p.ID == "" {
				return empty, errDiscussion
			}
			id := "ci:gl:" + p.ID
			if p.FinishedAt != nil {
				id += ":" + p.FinishedAt.UTC().Format(time.RFC3339)
			}
			if len(id) > 256 {
				return empty, errDiscussion
			}
			if !seen[id] {
				seen[id] = true
				out.Published = append(out.Published, id)
				out.Versions = append(out.Versions, domain.ScheduleVersion{
					ID:          id,
					State:       domain.ScheduleVersionCIFailed,
					SubmittedAt: p.FinishedAt,
				})
				out.Text[id] = "CI_FAILED GitLab pipeline " + p.ID + " (FAILED)"
			}
		}
	}
	slices.SortStableFunc(out.Versions, func(a, b domain.ScheduleVersion) int {
		switch {
		case a.SubmittedAt == nil && b.SubmittedAt == nil:
			return 0
		case a.SubmittedAt == nil:
			return 1
		case b.SubmittedAt == nil:
			return -1
		default:
			return a.SubmittedAt.Compare(*b.SubmittedAt)
		}
	})
	return out, nil
}
