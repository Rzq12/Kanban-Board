package main

// Revisions: a ticket that comes back to the backlog while its pull request is
// still open continues on that branch, with the review as input.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// branchInfo is a branch on GitHub and its newest open pull request, if any.
type branchInfo struct {
	Name string
	PR   *pullRequest
}

type pullRequest struct {
	URL               string
	IsCrossRepository bool
	Reviews           struct{ Nodes []comment }
	Comments          struct{ Nodes []comment }
	ReviewThreads     struct {
		Nodes []struct {
			IsResolved bool
			Path       string
			Line       int
			Comments   struct{ Nodes []comment }
		}
	}
}

type comment struct {
	Author            struct{ Login string }
	AuthorAssociation string
	State             string
	Body              string
	CreatedAt         time.Time
	SubmittedAt       time.Time
}

// Prepare decides which branch j works on. With an open pull request that is
// its branch, and the job carries the review; otherwise it is a branch name
// that is still free, because an old branch may belong to a merged or closed
// pull request and would refuse the push.
func (p gitPublisher) Prepare(ctx context.Context, j Job) (Job, error) {
	if j.Repo == "" {
		return j, nil
	}
	prefix := "ai/" + j.TicketID
	branches, err := p.Branches(ctx, j.Repo, prefix)
	if err != nil {
		return j, err
	}
	taken := map[string]bool{}
	for _, b := range branches {
		// The title may have changed since, so match on the ticket id only.
		if b.Name != prefix && !strings.HasPrefix(b.Name, prefix+"-") {
			continue
		}
		taken[b.Name] = true
		if b.PR != nil && !b.PR.IsCrossRepository {
			j.Branch, j.PR, j.Feedback = b.Name, b.PR.URL, b.PR.feedback()
			return j, nil
		}
	}
	base := j.Branch
	for n := 2; taken[j.Branch]; n++ {
		j.Branch = fmt.Sprintf("%s-%d", base, n)
	}
	return j, nil
}

// trusted reports whether the comment comes from someone with a role in the
// repository. On a public repo anyone can comment, and the agent acts on what
// it reads here.
func (c comment) trusted() bool {
	switch c.AuthorAssociation {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return strings.TrimSpace(c.Body) != ""
	}
	return false
}

func (c comment) write(b *strings.Builder) {
	at := c.CreatedAt
	if at.IsZero() {
		at = c.SubmittedAt
	}
	fmt.Fprintf(b, "**@%s**, %s", c.Author.Login, at.UTC().Format("2006-01-02 15:04 UTC"))
	if c.State != "" {
		fmt.Fprintf(b, ", %s", c.State)
	}
	fmt.Fprintf(b, "\n\n%s\n\n", strings.TrimSpace(c.Body))
}

// feedback renders the open review comments as Markdown for the agent.
func (pr *pullRequest) feedback() string {
	var general, code strings.Builder
	for _, list := range [][]comment{pr.Reviews.Nodes, pr.Comments.Nodes} {
		for _, c := range list {
			if c.trusted() {
				c.write(&general)
			}
		}
	}
	for _, th := range pr.ReviewThreads.Nodes {
		if th.IsResolved {
			continue
		}
		var talk strings.Builder
		for _, c := range th.Comments.Nodes {
			if c.trusted() {
				c.write(&talk)
			}
		}
		if talk.Len() == 0 {
			continue
		}
		where := fmt.Sprintf("%s:%d", th.Path, th.Line)
		if th.Line == 0 { // GitHub drops the line once the code under it changed
			where = th.Path + " (barisnya sudah berubah)"
		}
		fmt.Fprintf(&code, "### %s\n\n%s", where, talk.String())
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Review untuk %s\n\n", pr.URL)
	if general.Len() == 0 && code.Len() == 0 {
		b.WriteString("Belum ada komentar review. Lihat spesifikasi tiket untuk yang perlu diubah.\n")
		return b.String()
	}
	if general.Len() > 0 {
		b.WriteString("## Review dan komentar\n\n" + general.String())
	}
	if code.Len() > 0 {
		b.WriteString("## Komentar di kode yang belum resolved\n\n" + code.String())
	}
	return b.String()
}

// The page sizes stay small because GitHub limits the product of all of them.
const branchesQuery = `query($owner: String!, $name: String!, $prefix: String!) {
  repository(owner: $owner, name: $name) {
    refs(refPrefix: "refs/heads/", query: $prefix, first: 20) {
      nodes {
        name
        associatedPullRequests(states: OPEN, first: 1, orderBy: {field: CREATED_AT, direction: DESC}) {
          nodes {
            url
            isCrossRepository
            reviews(last: 50) { nodes { author { login } authorAssociation state submittedAt body } }
            comments(last: 50) { nodes { author { login } authorAssociation createdAt body } }
            reviewThreads(last: 100) {
              nodes { isResolved path line comments(first: 30) { nodes { author { login } authorAssociation createdAt body } } }
            }
          }
        }
      }
    }
  }
}`

// ghBranches lists the branches of repo whose name contains prefix.
func ghBranches(ctx context.Context, repo, prefix string) ([]branchInfo, error) {
	owner, name, _ := strings.Cut(repo, "/")
	cmd := exec.CommandContext(ctx, "gh", "api", "graphql",
		"-f", "owner="+owner, "-f", "name="+name, "-f", "prefix="+prefix, "-f", "query="+branchesQuery)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cari branch di %s: %v: %s", repo, err, redact(strings.TrimSpace(stderr.String())))
	}
	return parseBranches(out)
}

func parseBranches(raw []byte) ([]branchInfo, error) {
	var res struct {
		Data struct {
			Repository struct {
				Refs struct {
					Nodes []struct {
						Name                   string
						AssociatedPullRequests struct{ Nodes []pullRequest }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("baca jawaban GitHub: %w", err)
	}
	var list []branchInfo
	for _, n := range res.Data.Repository.Refs.Nodes {
		b := branchInfo{Name: n.Name}
		if prs := n.AssociatedPullRequests.Nodes; len(prs) > 0 {
			b.PR = &prs[0]
		}
		list = append(list, b)
	}
	return list, nil
}
