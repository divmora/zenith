package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPublishUpdatesTheOpenPullRequest(t *testing.T) {
	for _, platform := range []string{GitHub, GitLab} {
		res, dir, bare := repoWithRun(t)
		res.Revision = true
		git(t, dir, "push", "-q", bare, res.BaseSHA+":refs/heads/"+res.Branch)
		api := &fakeAPI{route: func(c call) (int, string) {
			switch {
			case c.Method != "GET":
				return 500, `{}`
			case strings.HasPrefix(c.Path, "/repos/o/r/pulls?"):
				return 200, fmt.Sprintf(`[{"number":7,"html_url":"u7","head":{"sha":%q},"base":{"ref":"develop"}}]`, res.BaseSHA)
			case strings.HasPrefix(c.Path, "/projects/o%2Fr/merge_requests?"):
				return 200, fmt.Sprintf(`[{"iid":6,"web_url":"fork","sha":"x","source_project_id":2,"target_project_id":1},
					{"iid":7,"web_url":"u7","sha":%q,"target_branch":"develop","source_project_id":1,"target_project_id":1}]`, res.BaseSHA)
			}
			return 404, `{}`
		}}
		srv := api.server(t)
		out, err := Publish(context.Background(), Options{Result: res, Dir: dir, Remote: remoteFor(t, platform, "o/r", srv.URL, bare), Token: "tok", PushProtocol: "file"})
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		if out.Created || out.Number != 7 || out.URL != "u7" || out.Base != "develop" || out.CommitSHA != res.CommitSHA {
			t.Errorf("%s: outcome = %+v", platform, out)
		}
		if got := git(t, bare, "rev-parse", "refs/heads/"+res.Branch); got != res.CommitSHA {
			t.Errorf("%s: remote is at %s", platform, got)
		}
		if len(api.posts()) != 0 {
			t.Errorf("%s: posted %+v", platform, api.posts())
		}
	}
}

func TestPublishStopsWhenTheBranchMovedOrIsClosed(t *testing.T) {
	for name, c := range map[string]struct {
		revision, hostKnows, fetched, closed bool
	}{
		"host reports the new commit":     {revision: true, hostKnows: true},
		"host is behind":                  {revision: true},
		"the new commit is in the clone":  {revision: true, hostKnows: true, fetched: true},
		"first run, branch moved since":   {},
		"first run, moved, commit in dir": {fetched: true},
		"pull request merged":             {revision: true, closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			res, dir, bare := repoWithRun(t)
			res.Revision = c.revision
			git(t, dir, "push", "-q", bare, res.BaseSHA+":refs/heads/"+res.Branch)
			// Someone pushes from another clone.
			other := t.TempDir()
			git(t, other, "clone", "-q", "-b", res.Branch, bare, ".")
			git(t, other, "commit", "-q", "--allow-empty", "-m", "by a person")
			git(t, other, "push", "-q", "origin", res.Branch)
			theirs := git(t, other, "rev-parse", "HEAD")
			if c.fetched {
				git(t, dir, "fetch", "-q", bare, res.Branch)
			}
			head := res.BaseSHA
			if c.hostKnows {
				head = theirs
			}
			api := &fakeAPI{route: func(cl call) (int, string) {
				if strings.HasPrefix(cl.Path, "/repos/o/r/pulls?") && !c.closed {
					return 200, fmt.Sprintf(`[{"number":7,"html_url":"u7","head":{"sha":%q}}]`, head)
				}
				return 200, map[bool]string{true: `[]`, false: `{}`}[strings.Contains(cl.Path, "/pulls")]
			}}
			srv := api.server(t)
			_, err := Publish(context.Background(), Options{Result: res, Dir: dir, Remote: remoteFor(t, GitHub, "o/r", srv.URL, bare), Token: "tok", PushProtocol: "file"})
			if c.closed {
				if err == nil || !strings.Contains(err.Error(), "no pull request") {
					t.Errorf("err = %v", err)
				}
			} else if !errors.Is(err, ErrBranchMoved) {
				t.Errorf("err = %v, want ErrBranchMoved", err)
			}
			if got := git(t, bare, "rev-parse", "refs/heads/"+res.Branch); got != theirs {
				t.Errorf("the person's commit is gone: remote is at %s", got)
			}
			if len(api.posts()) != 0 {
				t.Errorf("posted %+v", api.posts())
			}
		})
	}
}
