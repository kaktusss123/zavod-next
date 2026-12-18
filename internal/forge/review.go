package forge

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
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
    nodes { author { login } state submittedAt commit { oid } }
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
						Author      reviewAuthor
						State       string
						SubmittedAt *time.Time
						Commit      struct{ OID string }
					}
				}
			}
		}
	}
}

func (c *Client) CheckReview(ctx context.Context, target string) (string, bool, error) {
	owner, repo, num, ok := domain.ReviewTarget(target)
	if !ok {
		return "", false, errReviewUnknown
	}
	cfg, gen := c.snapshotConfig()
	bin, err := c.runner.LookPath(providerBinaryFromConfig(cfg, domain.ForgeProviderGitHub))
	if err != nil {
		return "", false, errReviewUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, queryCmdTimeout)
	defer cancel()
	res := c.runner.Run(ctx, ExecRequest{
		Binary: bin,
		Args:   []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + reviewQuery, "-f", "owner=" + owner, "-f", "repo=" + repo, "-F", "number=" + num},
		Env:    buildEnvFromConfig(cfg, domain.ForgeProviderGitHub),
	})
	_, current := c.snapshotConfig()
	var reply reviewResponse
	if res.Err != nil || res.ExitCode != 0 || ctx.Err() != nil || current != gen || json.Unmarshal(res.Stdout, &reply) != nil || len(reply.Errors) > 0 {
		return "", false, errReviewUnknown
	}
	item := reply.Data.Repository.PullRequest
	if !strings.EqualFold(reply.Data.Repository.NameWithOwner, owner+"/"+repo) || strconv.Itoa(item.Number) != num ||
		!reviewSHA.MatchString(item.HeadRefOid) || item.Author.Login == "" || item.Reviews.Nodes == nil || item.Reviews.TotalCount == nil {
		return "", false, errReviewUnknown
	}
	complete := *item.Reviews.TotalCount == len(item.Reviews.Nodes)
	for _, r := range item.Reviews.Nodes {
		switch r.State {
		case "DISMISSED", "PENDING":
			continue
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED":
			if r.SubmittedAt == nil || r.Author.Login == "" || !reviewSHA.MatchString(r.Commit.OID) {
				complete = false
				continue
			}
			if r.Commit.OID == item.HeadRefOid && !strings.EqualFold(r.Author.Login, item.Author.Login) {
				return item.HeadRefOid, true, nil
			}
		default:
			complete = false
		}
	}
	if !complete {
		return "", false, errReviewUnknown
	}
	return item.HeadRefOid, false, nil
}
