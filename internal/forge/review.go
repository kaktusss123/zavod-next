package forge

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// Read the head and reviews together. A truncated list can prove presence
// but cannot prove absence. Do not fetch review text or forward CLI errors.
const reviewQuery = `query($owner:String!, $repo:String!, $number:Int!) {
 repository(owner:$owner, name:$repo) {
  nameWithOwner
  pullRequest(number:$number) {
   number headRefOid author { login }
   reviews(last:100) {
    totalCount
    nodes { id author { login } state submittedAt commit { oid } }
   }
  }
 }
}`

var (
	reviewSHA        = regexp.MustCompile("^[0-9a-f]{40}$")
	errReviewUnknown = errors.New("could not verify GitHub reviews")
)

type reviewAuthor struct{ Login string }
type reviewResponse struct {
	Errors []json.RawMessage
	Data   struct {
		Repository struct {
			NameWithOwner string
			PullRequest   struct {
				Number     int
				HeadRefOid string
				Author     reviewAuthor
				Reviews    struct {
					TotalCount *int
					Nodes      []struct {
						ID          string
						Author      reviewAuthor
						State       string
						SubmittedAt *time.Time
						Commit      json.RawMessage
					}
				}
			}
		}
	}
}

func (c *Client) CheckReview(ctx context.Context, target string) (string, bool, error) {
	snap, err := c.readReviews(ctx, target, false)
	return snap.Head, len(snap.Versions) > 0, err
}

// ReviewSnapshot requires complete coverage, including IDs on previous heads.
// A review already published on another head must not appear new after a reset.
func (c *Client) ReviewSnapshot(ctx context.Context, target string) (domain.SourceSnapshot, error) {
	return c.readReviews(ctx, target, true)
}

func (c *Client) readReviews(ctx context.Context, target string, watch bool) (domain.SourceSnapshot, error) {
	owner, repo, num, ok := domain.ReviewTarget(target)
	if !ok {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	cfg, gen := c.snapshotConfig()
	bin, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitHub))
	if err != nil {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()
	res := c.runner.Run(ctx, ExecRequest{
		Binary: bin,
		Args:   []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + reviewQuery, "-f", "owner=" + owner, "-f", "repo=" + repo, "-F", "number=" + num},
		Env:    buildEnvFromConfig(cfg, domain.ForgeProviderGitHub),
	})
	_, current := c.snapshotConfig()
	if ctx.Err() != nil || current != gen {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	if res.Err != nil || res.ExitCode != 0 {
		if looksLikeQueryAuthError(strings.ToLower(combinedOutput(res))) {
			c.expireStatusCache(gen)
		}
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	var reply reviewResponse
	if json.Unmarshal(res.Stdout, &reply) != nil || len(reply.Errors) > 0 {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	item := reply.Data.Repository.PullRequest
	if !strings.EqualFold(reply.Data.Repository.NameWithOwner, owner+"/"+repo) || strconv.Itoa(item.Number) != num ||
		!reviewSHA.MatchString(item.HeadRefOid) || item.Author.Login == "" || item.Reviews.Nodes == nil || item.Reviews.TotalCount == nil {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	out := domain.SourceSnapshot{Head: item.HeadRefOid}
	if watch && *item.Reviews.TotalCount > 100 {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	complete := *item.Reviews.TotalCount == len(item.Reviews.Nodes)
	for _, r := range item.Reviews.Nodes {
		if r.State == "PENDING" {
			continue
		}
		if watch {
			if r.ID == "" || len(r.ID) > 256 || slices.Contains(out.Published, r.ID) {
				return domain.SourceSnapshot{}, errReviewUnknown
			}
			out.Published = append(out.Published, r.ID)
		}
		switch r.State {
		case "DISMISSED":
			continue
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED":
			// GitHub may return a null commit. Keep its published ID above,
			// but only the current head needs an author and submission time.
			if string(r.Commit) == "null" {
				continue
			}
			var commit struct{ OID string }
			if json.Unmarshal(r.Commit, &commit) != nil || !reviewSHA.MatchString(commit.OID) {
				complete = false
				continue
			}
			if commit.OID != item.HeadRefOid {
				continue
			}
			if r.SubmittedAt == nil || r.Author.Login == "" {
				complete = false
				continue
			}
			if !strings.EqualFold(r.Author.Login, item.Author.Login) {
				out.Versions = append(out.Versions, domain.ScheduleVersion{ID: r.ID, State: r.State, SubmittedAt: r.SubmittedAt})
				if !watch {
					return out, nil
				}
			}
		default:
			complete = false
		}
	}
	if !complete {
		return domain.SourceSnapshot{}, errReviewUnknown
	}
	return out, nil
}
