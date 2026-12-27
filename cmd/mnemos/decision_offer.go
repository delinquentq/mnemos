package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
)

// workLookupTimeout bounds one question to GitHub.
const workLookupTimeout = 20 * time.Second

// decisionOffers lists decisions whose work is finished and that have no
// outcome yet. It says nothing about how they turned out: finished work alone
// does not show whether the decision was good.
type decisionOffers struct {
	Offers []decisionOffer `json:"offers"`
	// NotRead is the work whose state could not be read, so nobody takes a
	// short list for a complete one.
	NotRead []unreadWork `json:"not_read"`
	// WithoutLink counts decisions without an outcome that name no task or
	// pull request, so nothing can be offered for them.
	WithoutLink int `json:"without_link"`
}

type decisionOffer struct {
	DecisionID string `json:"decision_id"`
	Statement  string `json:"statement"`
	Reference  string `json:"reference"`
	Seen       string `json:"seen"` // closed | closed as not planned | closed without merging | merged | reopened
	At         string `json:"at,omitempty"`
	Command    string `json:"command"`
}

type unreadWork struct {
	Reference string `json:"reference"`
	Reason    string `json:"reason"`
}

// githubWork is the part of GitHub's answer that is read. Pull requests are
// issues there, so one question serves both.
type githubWork struct {
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	ClosedAt    string `json:"closed_at"`
	PullRequest *struct {
		MergedAt string `json:"merged_at"`
	} `json:"pull_request"`
}

// seen says what happened to the work, empty while it is simply open.
func (g githubWork) seen() (what, at string) {
	switch {
	case g.PullRequest != nil && g.PullRequest.MergedAt != "":
		return "merged", g.PullRequest.MergedAt
	case g.State == "closed" && g.PullRequest != nil:
		return "closed without merging", g.ClosedAt
	case g.State == "closed" && g.StateReason == "not_planned":
		return "closed as not planned", g.ClosedAt
	case g.State == "closed":
		return "closed", g.ClosedAt
	case g.StateReason == "reopened":
		return "reopened", ""
	}
	return "", ""
}

// readGitHubWork asks GitHub through the person's own gh. ref is owner/repo#n,
// in the exact form the store accepts.
func readGitHubWork(ctx context.Context, ref string) (githubWork, error) {
	repo, number, ok := strings.Cut(ref, "#")
	if _, name, _ := strings.Cut(repo, "/"); !ok || name == "." || name == ".." {
		return githubWork{}, fmt.Errorf("%s names no repository on GitHub", ref)
	}
	ctx, cancel := context.WithTimeout(ctx, workLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "repos/"+repo+"/issues/"+number) //nolint:gosec // G204: the reference has GitHub's exact form
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	switch {
	case ctx.Err() != nil:
		return githubWork{}, fmt.Errorf("no answer within %s", workLookupTimeout)
	case err != nil:
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return githubWork{}, errors.New(line)
		}
		return githubWork{}, err
	}
	var work githubWork
	if err := json.Unmarshal(out, &work); err != nil || (work.State != "open" && work.State != "closed") {
		return githubWork{}, errors.New("gh gave an answer that is not an issue or pull request")
	}
	return work, nil
}

// findDecisionOffers asks once for every task and pull request that somebody
// gave for a decision without an outcome.
func findDecisionOffers(ctx context.Context, decisions []decisionread.Decision, read func(context.Context, string) (githubWork, error)) decisionOffers {
	out := decisionOffers{Offers: []decisionOffer{}, NotRead: []unreadWork{}}
	type answer struct {
		work githubWork
		err  error
	}
	answers := map[string]answer{}
	for _, d := range decisions {
		if d.OutcomeID != "" {
			continue
		}
		linked := false
		for _, r := range d.References {
			kind := domain.ReferenceKind(r.Kind)
			if r.Origin != string(domain.ReferenceGiven) || (kind != domain.ReferenceTask && kind != domain.ReferencePullRequest) {
				continue
			}
			linked = true
			a, asked := answers[r.Ref]
			if !asked {
				a.work, a.err = read(ctx, r.Ref)
				answers[r.Ref] = a
				if a.err != nil {
					out.NotRead = append(out.NotRead, unreadWork{Reference: r.Ref, Reason: a.err.Error()})
				}
			}
			if a.err != nil {
				continue
			}
			if what, at := a.work.seen(); what != "" {
				out.Offers = append(out.Offers, decisionOffer{
					DecisionID: d.ID, Statement: d.Statement, Reference: r.Ref, Seen: what, At: at,
					Command: "mnemos decision outcome " + d.ID + " --result <success|failure|partial> --notes <what was seen>",
				})
			}
		}
		if !linked {
			out.WithoutLink++
		}
	}
	return out
}

// handleDecisionOffer answers `decision outcome --offer`. It writes nothing. It
// is the only place that opens a reference, and only when a person starts it
// (ADR 0051, section 2).
func handleDecisionOffer(ctx context.Context) {
	conn, err := openConn(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "open store"))
		return
	}
	defer closeConn(conn)
	stored, err := conn.Decisions.ListAll(ctx)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	decisions, err := decisionread.Read(ctx, conn, stored, time.Now().UTC(), nil)
	if err != nil {
		exitWithMnemosError(false, NewSystemError(err, "list decisions"))
		return
	}
	_, noGH := exec.LookPath("gh")
	asked := 0
	offers := findDecisionOffers(ctx, decisions, func(ctx context.Context, ref string) (githubWork, error) {
		asked++
		if noGH != nil {
			return githubWork{}, errors.New("GitHub's command gh is not installed")
		}
		return readGitHubWork(ctx, ref)
	})
	if asked > 0 && len(offers.NotRead) == asked {
		first := offers.NotRead[0]
		exitWithMnemosError(false, NewSystemError(errors.New(first.Reason), "could not read any of the %d linked tasks and pull requests with gh, the first is %s", asked, first.Reference))
		return
	}
	emitJSON(offers)
}
