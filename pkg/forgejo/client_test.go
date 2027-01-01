package forgejo

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Client must satisfy the API interface the engine depends on.
var _ API = (*Client)(nil)

// recordedRequest captures the fields of the most recent request seen by a
// test server.
type recordedRequest struct {
	method string
	path   string
	query  url.Values
	auth   string
}

// newTestServer starts an httptest server that records each request and
// serves the given handler. A handler serving a listing reports its own
// X-Total-Count, the way the forge reports a listing (§forgejo/client/listing):
// a listing with no total runs to an empty page, so a list handler that
// answers every page with rows must say how many rows the listing holds.
func newTestServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *recordedRequest) {
	t.Helper()
	rec := &recordedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.method = r.Method
		rec.path = r.URL.Path
		rec.query = r.URL.Query()
		rec.auth = r.Header.Get("Authorization")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// issueJSON returns a minimal Forgejo issue JSON object.
func issueJSON(number int, repoFullName string) map[string]any {
	return map[string]any{
		"number":     number,
		"title":      "issue " + strconv.Itoa(number),
		"state":      "open",
		"labels":     []map[string]any{{"name": "agentic-auto-merge"}},
		"body":       "body of issue " + strconv.Itoa(number),
		"updated_at": "2026-09-16T13:25:18Z",
		"html_url":   "https://forge.example.com/" + repoFullName + "/issues/" + strconv.Itoa(number),
		"repository": map[string]any{"full_name": repoFullName},
	}
}

func TestNew_TrimsTrailingSlash(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	c := New(srv.URL+"/", "test-token", nil)
	if _, err := c.ListOpenIssues("acme", "maitred"); err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues", rec.path)
	}
}

func TestListOrgRepositories(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id": 1, "name": "maitred", "full_name": "acme/maitred",
				"owner":    map[string]any{"login": "acme"},
				"html_url": "https://forge.example.com/acme/maitred",
				"topics":   []string{"maitred-enabled", "engine"},
				// The repository units the listing reports; the sweep uses
				// them to read a `404` from the issue listing and to decide
				// whether to list pulls at all
				// (§forgejo/reconciliation/the-sweep).
				"has_pull_requests": true,
				"has_issues":        true,
			},
			{
				"id": 2, "name": "other", "full_name": "acme/other",
				"owner":             map[string]any{"login": "acme"},
				"html_url":          "https://forge.example.com/acme/other",
				"topics":            []string{},
				"has_pull_requests": false,
			},
		})
	})

	c := New(srv.URL, "test-token", nil)
	repos, err := c.ListOrgRepositories("acme")
	if err != nil {
		t.Fatalf("ListOrgRepositories: %v", err)
	}
	if rec.path != "/api/v1/orgs/acme/repos" {
		t.Errorf("path = %q, want /api/v1/orgs/acme/repos", rec.path)
	}
	if rec.auth != "Bearer test-token" {
		t.Errorf("Authorization = %q, want Bearer test-token", rec.auth)
	}
	if len(repos) != 2 {
		t.Fatalf("got %d repos, want 2", len(repos))
	}
	want := Repository{
		ID: 1, Name: "maitred", FullName: "acme/maitred", Owner: "acme",
		HTMLURL:         "https://forge.example.com/acme/maitred",
		Topics:          []string{"maitred-enabled", "engine"},
		HasIssues:       true,
		HasPullRequests: true,
	}
	if !reflect.DeepEqual(repos[0], want) {
		t.Errorf("repos[0] = %+v, want %+v", repos[0], want)
	}
	if repos[1].HasPullRequests {
		t.Errorf("repos[1].HasPullRequests = true, want false (the unit is off)")
	}
	if repos[1].HasIssues {
		t.Errorf("repos[1].HasIssues = true, want false (the unit is off)")
	}
}

func TestListOrgRepositories_Pagination(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if r.URL.Query().Get("limit") != "50" {
			t.Errorf("limit = %q, want 50", r.URL.Query().Get("limit"))
		}
		n := 50
		if page == 3 {
			n = 10
		}
		w.Header().Set("X-Total-Count", "110")
		_, _ = w.Write([]byte(reposJSON(n)))
	})

	c := New(srv.URL, "test-token", nil)
	repos, err := c.ListOrgRepositories("acme")
	if err != nil {
		t.Fatalf("ListOrgRepositories: %v", err)
	}
	if len(repos) != 110 {
		t.Fatalf("got %d repos, want 110 (3 pages)", len(repos))
	}
}

// threeRows is one page of any listing: three objects every wire type here
// decodes, so one fixture serves every list operation.
const threeRows = `[{"number":1,"name":"row1","body":"b1","user":{"login":"a"}},` +
	`{"number":2,"name":"row2","body":"b2","user":{"login":"b"}},` +
	`{"number":3,"name":"row3","body":"b3","user":{"login":"c"}}]`

// rowsJSON is a page of n objects of the same shape as threeRows.
func rowsJSON(n int) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"number":%d,"name":"row%d","body":"b","user":{"login":"a"}}`, i+1, i+1)
	}
	b.WriteByte(']')
	return b.String()
}

// reposJSON is a page of n repository objects, the shape the org listing
// serves.
func reposJSON(n int) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"r%d","full_name":"acme/r%d","owner":{"login":"acme"}}`, i, i)
	}
	b.WriteByte(']')
	return b.String()
}

// TestListOperations_TruncatedPageFails: every list operation the client
// offers is exhaustive, so a page that comes back short while the forge's
// reported total says rows remain fails the listing instead of being walked as
// its end (§forgejo/client/listing, maitred#340).
func TestListOperations_TruncatedPageFails(t *testing.T) {
	cases := []struct {
		name string
		call func(*Client) error
	}{
		{"ListOrgRepositories", func(c *Client) error { _, err := c.ListOrgRepositories("acme"); return err }},
		{"ListOpenIssues", func(c *Client) error { _, err := c.ListOpenIssues("acme", "maitred"); return err }},
		{"ListAllIssues", func(c *Client) error { _, err := c.ListAllIssues("acme", "maitred"); return err }},
		{"ListOpenPullRequests", func(c *Client) error { _, err := c.ListOpenPullRequests("acme", "maitred"); return err }},
		{"IssueBlocks", func(c *Client) error { _, err := c.IssueBlocks("acme", "maitred", 7); return err }},
		{"IssueDependencies", func(c *Client) error { _, err := c.IssueDependencies("acme", "maitred", 7); return err }},
		{"ListPullRequestReviews", func(c *Client) error { _, err := c.ListPullRequestReviews("acme", "maitred", 7); return err }},
		{"ListIssueComments", func(c *Client) error { _, err := c.ListIssueComments("acme", "maitred", 7); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Total-Count", "30")
				_, _ = w.Write([]byte(threeRows))
			})
			err := tc.call(New(srv.URL, "test-token", nil))
			if err == nil {
				t.Fatalf("%s succeeded on a listing whose total says rows are missing", tc.name)
			}
			if !strings.Contains(err.Error(), "enumeration") {
				t.Errorf("%s error = %q, want it to name the enumeration", tc.name, err)
			}
		})
	}
}

// TestListOpenIssues_TotalCompletesAShortPage: a page shorter than the page
// size asked for ends a listing when the forge's reported total says every row
// is collected, and costs no second request
// (§forgejo/client/listing).
func TestListOpenIssues_TotalCompletesAShortPage(t *testing.T) {
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Total-Count", "3")
		_, _ = w.Write([]byte(threeRows))
	})

	issues, err := New(srv.URL, "test-token", nil).ListOpenIssues("acme", "maitred")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if len(issues) != 3 {
		t.Fatalf("got %d issues, want 3", len(issues))
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("%d request(s) for a listing the total says is complete, want 1", n)
	}
}

// TestListOpenIssues_UnusableTotalPagesUntilEmpty: a reported total that is
// zero, negative or malformed proves nothing about the listing — a zero
// beside a page of rows is the silent truncation maitred#340 exists to
// remove — so it is treated as no total reported and paging runs to an empty
// page, neither ending early nor failing (§forgejo/client/listing).
func TestListOpenIssues_UnusableTotalPagesUntilEmpty(t *testing.T) {
	for _, total := range []string{"0", "-1", "abc"} {
		t.Run(total, func(t *testing.T) {
			var requests atomic.Int64
			srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("X-Total-Count", total)
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(threeRows))
					return
				}
				_, _ = w.Write([]byte(`[]`))
			})
			issues, err := New(srv.URL, "test-token", nil).ListOpenIssues("acme", "maitred")
			if err != nil {
				t.Fatalf("ListOpenIssues with total %q: %v", total, err)
			}
			if len(issues) != 3 {
				t.Fatalf("got %d issues, want 3: the listing must run to the empty page", len(issues))
			}
			if n := requests.Load(); n != 2 {
				t.Errorf("%d request(s), want 2: an unusable total is no total, not a fatal one", n)
			}
		})
	}
}

// TestListOrgRepositories_NoTotalPagesUntilEmpty: where the forge reports no
// total, a short page is not the end of the listing — paging continues until a
// page arrives empty (§forgejo/client/listing). The handler reports no total.
func TestListOrgRepositories_NoTotalPagesUntilEmpty(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := 50
		if page == 3 {
			n = 10
		}
		if page > 3 {
			n = 0
		}
		_, _ = w.Write([]byte(reposJSON(n)))
	})

	repos, err := New(srv.URL, "test-token", nil).ListOrgRepositories("acme")
	if err != nil {
		t.Fatalf("ListOrgRepositories: %v", err)
	}
	if len(repos) != 110 {
		t.Fatalf("got %d repos, want 110 (the short third page is not the end without a total)", len(repos))
	}
}

// TestListOrgRepositories_StuckPagingFailsAtTheCeiling: a forge that ignores
// the page parameter answers every page with the same rows, so no page ever
// arrives empty; the listing fails as an enumeration rather than appending
// duplicates forever (§forgejo/client/listing).
func TestListOrgRepositories_StuckPagingFailsAtTheCeiling(t *testing.T) {
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(threeRows))
	})
	_, err := New(srv.URL, "test-token", nil).ListOrgRepositories("acme")
	if err == nil {
		t.Fatal("ListOrgRepositories succeeded on a forge that never ends the listing")
	}
	if !strings.Contains(err.Error(), "enumeration") {
		t.Errorf("error = %q, want it to name the enumeration", err)
	}
	if n := requests.Load(); n != maxListPages {
		t.Errorf("%d requests, want the ceiling of %d", n, maxListPages)
	}
}

// TestListOpenIssues_FullPageNeverEndsAListing: only a page shorter than the
// page size — with the reported total agreeing, or an empty one — is ever the
// end of a listing. A reported total behind the rows served must not accept a
// full page as the end on the count alone: that tail going uncollected is the
// silent narrowing maitred#340 exists to remove (§forgejo/client/listing).
func TestListOpenIssues_FullPageNeverEndsAListing(t *testing.T) {
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Total-Count", "60")
		switch r.URL.Query().Get("page") {
		case "3":
			_, _ = w.Write([]byte(rowsJSON(10)))
		case "4":
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(rowsJSON(50)))
		}
	})
	issues, err := New(srv.URL, "test-token", nil).ListOpenIssues("acme", "maitred")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if len(issues) != 110 {
		t.Fatalf("got %d issues, want 110: a full page is not the end of a listing", len(issues))
	}
	if n := requests.Load(); n != 3 {
		t.Errorf("%d requests, want 3 (the short page the total agrees with ends it)", n)
	}
}

// TestListOrgRepositories_ListingLargerThanTheCeilingCompletes: the ceiling
// of pages bounds only the paging a reported total does not already account
// for, so a listing of more rows than maxListPages pages hold still
// completes — it ends on the empty page past the reported total, not on a
// ceiling that would fail a healthy listing forever (§forgejo/client/listing).
func TestListOrgRepositories_ListingLargerThanTheCeilingCompletes(t *testing.T) {
	const rows = maxListPages*pageLimit + 100
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("X-Total-Count", strconv.Itoa(rows))
		n := rows - (page-1)*pageLimit
		if n > pageLimit {
			n = pageLimit
		}
		_, _ = w.Write([]byte(rowsJSON(n)))
	})
	repos, err := New(srv.URL, "test-token", nil).ListOrgRepositories("acme")
	if err != nil {
		t.Fatalf("ListOrgRepositories: %v", err)
	}
	if len(repos) != rows {
		t.Fatalf("got %d repos, want %d", len(repos), rows)
	}
	if n, want := requests.Load(), int64(rows/pageLimit+1); n != want {
		t.Errorf("%d requests, want %d", n, want)
	}
}

// TestListOrgRepositories_DeadlineBoundsAStuckListing: a reported total
// lifts the page budget, so a forge that reports a large total while
// ignoring the page parameter would otherwise decide how many requests one
// listing walks; the client's own clock ends it instead, as an enumeration
// failure.
func TestListOrgRepositories_DeadlineBoundsAStuckListing(t *testing.T) {
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("X-Total-Count", "100000")
		_, _ = w.Write([]byte(reposJSON(50)))
	})
	c := New(srv.URL, "test-token", nil)
	c.listDeadline = 50 * time.Millisecond
	_, err := c.ListOrgRepositories("acme")
	if err == nil {
		t.Fatal("ListOrgRepositories succeeded on a listing that outlived its deadline")
	}
	if !strings.Contains(err.Error(), "enumeration") {
		t.Errorf("error = %q, want it to name the enumeration", err)
	}
	if n := requests.Load(); n >= 100000/pageLimit {
		t.Errorf("%d requests, want the clock, not the reported total, to bound the listing", n)
	}
}

// TestListOpenIssues_EmptyPageContradictedByTheTotalFails: an empty page
// ends a listing only where nothing reports rows still uncollected against
// it; with a reported total ahead of the rows collected, an empty page
// fails closed rather than handing back a listing truncated at the last
// full page — the silent narrowing maitred#340 was filed against
// (§forgejo/client/listing).
func TestListOpenIssues_EmptyPageContradictedByTheTotalFails(t *testing.T) {
	var requests atomic.Int64
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Total-Count", "60")
		if r.URL.Query().Get("page") == "1" {
			_, _ = w.Write([]byte(rowsJSON(50)))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	_, err := New(srv.URL, "test-token", nil).ListOpenIssues("acme", "maitred")
	if err == nil {
		t.Fatal("ListOpenIssues succeeded on an empty page whose total says 10 rows are uncollected")
	}
	if !strings.Contains(err.Error(), "enumeration") {
		t.Errorf("error = %q, want it to name the enumeration", err)
	}
	if n := requests.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestListOpenIssues(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "1")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			issueJSON(48, "acme/maitred"),
		})
	})

	c := New(srv.URL, "test-token", nil)
	issues, err := c.ListOpenIssues("acme", "maitred")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues", rec.path)
	}
	if got := rec.query.Get("state"); got != "open" {
		t.Errorf("state = %q, want open", got)
	}
	if len(issues) != 1 {
		t.Fatalf("got %d issues, want 1", len(issues))
	}
	want := Issue{
		Number:     48,
		Title:      "issue 48",
		State:      "open",
		Labels:     []string{"agentic-auto-merge"},
		Body:       "body of issue 48",
		UpdatedAt:  time.Date(2026, 9, 16, 13, 25, 18, 0, time.UTC),
		HTMLURL:    "https://forge.example.com/acme/maitred/issues/48",
		Repository: "acme/maitred",
	}
	if !reflect.DeepEqual(issues[0], want) {
		t.Errorf("issues[0] = %+v, want %+v", issues[0], want)
	}
}

func TestListOpenPullRequests(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "1")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"number": 58, "title": "a PR", "state": "open",
				"merged": false, "mergeable": true,
				"head":       map[string]any{"sha": "abc123"},
				"labels":     []map[string]any{{"name": "ready"}},
				"user":       map[string]any{"login": "alice"},
				"body":       "Summary.\n\nFixes #48",
				"updated_at": "2026-09-18T02:56:38Z",
				"html_url":   "https://forge.example.com/acme/maitred/pulls/58",
			},
		})
	})

	c := New(srv.URL, "test-token", nil)
	pulls, err := c.ListOpenPullRequests("acme", "maitred")
	if err != nil {
		t.Fatalf("ListOpenPullRequests: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/pulls" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/pulls", rec.path)
	}
	if got := rec.query.Get("state"); got != "open" {
		t.Errorf("state = %q, want open", got)
	}
	if len(pulls) != 1 {
		t.Fatalf("got %d pulls, want 1", len(pulls))
	}
	if pulls[0].HeadSHA != "abc123" {
		t.Errorf("HeadSHA = %q, want abc123", pulls[0].HeadSHA)
	}
	if pulls[0].Labels[0] != "ready" {
		t.Errorf("Labels = %v, want [ready]", pulls[0].Labels)
	}
	// The PR's author is the login of its user: the fix-feedback
	// ownership gate reads it (§forgejo/client/operations,
	// maitred#143).
	if pulls[0].Author != "alice" {
		t.Errorf("Author = %q, want alice", pulls[0].Author)
	}
	// The listing carries the PR's body: the sync predicate resolves a
	// member's delivering PR through the auto-close reference it holds
	// (§forgejo/client/operations, §forgejo/decisions/sync-set).
	if pulls[0].Body != "Summary.\n\nFixes #48" {
		t.Errorf("Body = %q, want the PR's text", pulls[0].Body)
	}
}

func TestGetIssue(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(issueJSON(48, "acme/maitred"))
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues/48" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues/48", rec.path)
	}
	if issue.Number != 48 || issue.State != "open" || issue.Repository != "acme/maitred" {
		t.Errorf("issue = %+v, want number 48, state open, repo acme/maitred", *issue)
	}
	// The body is carried: the landing set's revision digests the
	// grouping issue's text, which is where the merge order lives
	// (§forgejo/decisions/sync-set).
	if issue.Body != "body of issue 48" {
		t.Errorf("body = %q, want the issue's text", issue.Body)
	}
}

func TestGetIssue_IsPull(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		issue := issueJSON(48, "acme/maitred")
		// The issue API reports a pull request via the non-null
		// "pull_request" object (PullRequestMeta); there is no is_pull
		// field in the issue API response.
		issue["pull_request"] = map[string]any{
			"url":    "https://forge.example.com/acme/maitred/pulls/48",
			"merged": false,
			"head":   map[string]any{"sha": "abc123"},
			"base":   map[string]any{"sha": "def456"},
		}
		_ = json.NewEncoder(w).Encode(issue)
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if !issue.IsPull {
		t.Errorf("IsPull = false, want true (non-null pull_request in the payload)")
	}
}

func TestGetIssue_NotPull(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(issueJSON(48, "acme/maitred"))
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.IsPull {
		t.Errorf("IsPull = true, want false (no pull_request in the payload)")
	}
}

// TestGetIssue_Author pins that the issue's author is read from the
// API's "user" object: the author is reported for reporting purposes;
// authorship gates nothing (§forgejo/decisions/transition-table,
// maitred#135).
func TestGetIssue_Author(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		issue := issueJSON(48, "acme/maitred")
		issue["user"] = map[string]any{"login": "decomposer"}
		_ = json.NewEncoder(w).Encode(issue)
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.Author != "decomposer" {
		t.Errorf("Author = %q, want %q", issue.Author, "decomposer")
	}
}

// TestGetIssue_AuthorAbsent pins that an issue payload without a
// "user" object yields an empty author, which matches no configured
// identity (§forgejo/decisions/loop-prevention).
func TestGetIssue_AuthorAbsent(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(issueJSON(48, "acme/maitred"))
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.Author != "" {
		t.Errorf("Author = %q, want empty", issue.Author)
	}
}

func TestGetIssue_NotFound(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Issue not found","url":"https://forge.example.com/api/swagger"}`))
	})

	c := New(srv.URL, "test-token", nil)
	_, err := c.GetIssue("acme", "maitred", 999)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want 404", apiErr.StatusCode)
	}
	if !strings.Contains(apiErr.Error(), "Issue not found") {
		t.Errorf("error = %q, want it to contain the API message", apiErr.Error())
	}
}

func TestGetPullRequest(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 58, "title": "a PR", "state": "closed",
			"merged": true, "mergeable": true,
			"head":       map[string]any{"sha": "4db2ef6"},
			"user":       map[string]any{"login": "implementer"},
			"body":       "Summary.\n\nFixes #48",
			"updated_at": "2026-09-18T02:56:38Z",
			"html_url":   "https://forge.example.com/acme/maitred/pulls/58",
		})
	})

	c := New(srv.URL, "test-token", nil)
	pr, err := c.GetPullRequest("acme", "maitred", 58)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/pulls/58" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/pulls/58", rec.path)
	}
	if !pr.Merged || !pr.Mergeable || pr.State != "closed" || pr.HeadSHA != "4db2ef6" {
		t.Errorf("pr = %+v, want merged, mergeable, closed, head 4db2ef6", *pr)
	}
	// The re-fetch carries the PR's author for the fix-feedback
	// ownership gate (§forgejo/client/operations, maitred#143).
	if pr.Author != "implementer" {
		t.Errorf("Author = %q, want implementer", pr.Author)
	}
	if pr.Body != "Summary.\n\nFixes #48" {
		t.Errorf("Body = %q, want the PR's text", pr.Body)
	}
}

// TestGetPullRequest_NoUserIsEmptyAuthor pins that a PR response
// without a user object yields an empty author rather than an error
// (§forgejo/client/operations).
func TestGetPullRequest_NoUserIsEmptyAuthor(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 58, "title": "a PR", "state": "open",
			"head": map[string]any{"sha": "abc123"},
		})
	})

	c := New(srv.URL, "test-token", nil)
	pr, err := c.GetPullRequest("acme", "maitred", 58)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if pr.Author != "" {
		t.Errorf("Author = %q, want empty", pr.Author)
	}
}

func TestIssueBlocks_CrossRepo(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		pr := issueJSON(49, "acme/maitred")
		pr["pull_request"] = map[string]any{
			"url":    "https://forge.example.com/acme/maitred/pulls/49",
			"merged": true,
		}
		blocked := issueJSON(7, "acme/other-repo")
		blocked["labels"] = []map[string]any{{"name": "outcome"}}
		w.Header().Set("X-Total-Count", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			pr,
			blocked,
		})
	})

	c := New(srv.URL, "test-token", nil)
	blocked, err := c.IssueBlocks("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("IssueBlocks: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues/48/blocks" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues/48/blocks", rec.path)
	}
	if len(blocked) != 2 {
		t.Fatalf("got %d blocked issues, want 2", len(blocked))
	}
	if !blocked[0].IsPull {
		t.Errorf("blocked[0].IsPull = false, want true (non-null pull_request)")
	}
	if blocked[1].IsPull {
		t.Errorf("blocked[1].IsPull = true, want false (no pull_request)")
	}
	if blocked[1].Repository != "acme/other-repo" {
		t.Errorf("blocked[1].Repository = %q, want acme/other-repo (cross-repo)", blocked[1].Repository)
	}
	// The labels survive the wire mapping. The teardown's emptiness test
	// is a label test on exactly these rows, so a projection that drops
	// them would silently read a spared tracker as a deletable member and
	// re-fire the order on every sweep (§forgejo/webhook/re-fetch,
	// §forgejo/decisions/forest-teardown).
	if !reflect.DeepEqual(blocked[1].Labels, []string{"outcome"}) {
		t.Errorf("blocked[1].Labels = %v, want [outcome]: the labels must survive the mapping", blocked[1].Labels)
	}
	// The description survives the wire mapping too: the tracker-block write
	// splices into the body this row carries, so a projection that dropped
	// it would leave the tick with nothing to splice into
	// (§forgejo/client/operations, §forgejo/reconciliation/the-tracker-block).
	if blocked[1].Body != "body of issue 7" {
		t.Errorf("blocked[1].Body = %q, want %q: the body must survive the mapping, since the tracker-block write splices into this row's description",
			blocked[1].Body, "body of issue 7")
	}
}

func TestIssueDependencies(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		pr := issueJSON(46, "acme/maitred")
		pr["pull_request"] = map[string]any{
			"url":    "https://forge.example.com/acme/maitred/pulls/46",
			"merged": false,
		}
		w.Header().Set("X-Total-Count", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			issueJSON(47, "acme/maitred"),
			pr,
		})
	})

	c := New(srv.URL, "test-token", nil)
	deps, err := c.IssueDependencies("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("IssueDependencies: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues/48/dependencies" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues/48/dependencies", rec.path)
	}
	if len(deps) != 2 || deps[0].Number != 47 {
		t.Fatalf("deps = %+v, want issues #47 and #46", deps)
	}
	if deps[0].IsPull {
		t.Errorf("deps[0].IsPull = true, want false (no pull_request)")
	}
	if !deps[1].IsPull {
		t.Errorf("deps[1].IsPull = false, want true (non-null pull_request)")
	}
}

func TestListPullRequestReviews(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"state":        "APPROVED",
				"user":         map[string]any{"login": "s-reviewer"},
				"commit_id":    "91161c7",
				"submitted_at": "2026-09-17T23:51:30Z",
			},
			{
				"state":        "REQUEST_CHANGES",
				"user":         map[string]any{"login": "s-reviewer"},
				"commit_id":    "1f5401a",
				"submitted_at": "2026-09-17T20:00:00Z",
			},
		})
	})

	c := New(srv.URL, "test-token", nil)
	reviews, err := c.ListPullRequestReviews("acme", "maitred", 58)
	if err != nil {
		t.Fatalf("ListPullRequestReviews: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/pulls/58/reviews" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/pulls/58/reviews", rec.path)
	}
	if len(reviews) != 2 {
		t.Fatalf("got %d reviews, want 2", len(reviews))
	}
	want := Review{
		Event:       "APPROVED",
		Author:      "s-reviewer",
		CommitID:    "91161c7",
		SubmittedAt: time.Date(2026, 9, 17, 23, 51, 30, 0, time.UTC),
	}
	if reviews[0] != want {
		t.Errorf("reviews[0] = %+v, want %+v", reviews[0], want)
	}
}

// TestListIssueComments pins the comment read the forest digest uses:
// only the author login and the body are mapped, and a comment without
// a user object yields an empty author (§forgejo/client/operations,
// §forgejo/decisions/actionable-state-digest).
func TestListIssueComments(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"body": "human words", "user": map[string]any{"login": "operator"}},
			{"body": "anonymous words"},
		})
	})

	c := New(srv.URL, "test-token", nil)
	comments, err := c.ListIssueComments("acme", "maitred", 12)
	if err != nil {
		t.Fatalf("ListIssueComments: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues/12/comments" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues/12/comments", rec.path)
	}
	want := []Comment{
		{Author: "operator", Body: "human words"},
		{Author: "", Body: "anonymous words"},
	}
	if len(comments) != len(want) {
		t.Fatalf("got %d comments, want %d", len(comments), len(want))
	}
	for i, c := range comments {
		if c != want[i] {
			t.Errorf("comments[%d] = %+v, want %+v", i, c, want[i])
		}
	}
}

func TestServerError(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	})

	c := New(srv.URL, "test-token", nil)
	_, err := c.ListOpenIssues("acme", "maitred")
	if err == nil {
		t.Fatal("want error, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusInternalServerError || apiErr.Message != "boom" {
		t.Errorf("apiErr = %+v, want 500 boom", apiErr)
	}
}

func TestError_NonJSONBody(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html>bad gateway</html>`))
	})

	c := New(srv.URL, "test-token", nil)
	_, err := c.GetIssue("acme", "maitred", 1)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusBadGateway {
		t.Errorf("StatusCode = %d, want 502", apiErr.StatusCode)
	}
	if !strings.Contains(apiErr.Error(), "bad gateway") {
		t.Errorf("error = %q, want it to contain the raw body", apiErr.Error())
	}
}

func TestAuthHeader_AllOperations(t *testing.T) {
	// Every operation reads but the one mutation, which is a PATCH of an
	// issue's body (§forgejo/client/the-one-mutation).
	ops := []struct {
		name   string
		method string
		call   func(c *Client) error
	}{
		{"ListOrgRepositories", http.MethodGet, func(c *Client) error { _, err := c.ListOrgRepositories("acme"); return err }},
		{"ListOpenIssues", http.MethodGet, func(c *Client) error { _, err := c.ListOpenIssues("acme", "maitred"); return err }},
		{"ListAllIssues", http.MethodGet, func(c *Client) error { _, err := c.ListAllIssues("acme", "maitred"); return err }},
		{"ListOpenPullRequests", http.MethodGet, func(c *Client) error { _, err := c.ListOpenPullRequests("acme", "maitred"); return err }},
		{"GetIssue", http.MethodGet, func(c *Client) error { _, err := c.GetIssue("acme", "maitred", 1); return err }},
		{"GetPullRequest", http.MethodGet, func(c *Client) error { _, err := c.GetPullRequest("acme", "maitred", 1); return err }},
		{"IssueBlocks", http.MethodGet, func(c *Client) error { _, err := c.IssueBlocks("acme", "maitred", 1); return err }},
		{"IssueDependencies", http.MethodGet, func(c *Client) error { _, err := c.IssueDependencies("acme", "maitred", 1); return err }},
		{"ListPullRequestReviews", http.MethodGet, func(c *Client) error { _, err := c.ListPullRequestReviews("acme", "maitred", 1); return err }},
		{"UpdateIssueBody", http.MethodPatch, func(c *Client) error { return c.UpdateIssueBody("acme", "maitred", 1, "body") }},
	}
	for _, op := range ops {
		srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			// Single-object endpoints (issues/N, pulls/N) take an object;
			// list endpoints take an array.
			if strings.HasSuffix(r.URL.Path, "/blocks") ||
				strings.HasSuffix(r.URL.Path, "/dependencies") ||
				strings.HasSuffix(r.URL.Path, "/reviews") ||
				strings.HasSuffix(r.URL.Path, "/repos") ||
				strings.HasSuffix(r.URL.Path, "/issues") ||
				strings.HasSuffix(r.URL.Path, "/pulls") {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		})
		c := New(srv.URL, "secret-token", nil)
		if err := op.call(c); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if rec.auth != "Bearer secret-token" {
			t.Errorf("%s: Authorization = %q, want Bearer secret-token", op.name, rec.auth)
		}
		if rec.method != op.method {
			t.Errorf("%s: method = %q, want %s", op.name, rec.method, op.method)
		}
	}
}

func TestAllOperations_SurfaceAPIError(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"unavailable"}`))
	})
	c := New(srv.URL, "test-token", nil)

	ops := map[string]func() error{
		"ListOrgRepositories":    func() error { _, err := c.ListOrgRepositories("acme"); return err },
		"ListOpenIssues":         func() error { _, err := c.ListOpenIssues("acme", "maitred"); return err },
		"ListAllIssues":          func() error { _, err := c.ListAllIssues("acme", "maitred"); return err },
		"ListOpenPullRequests":   func() error { _, err := c.ListOpenPullRequests("acme", "maitred"); return err },
		"GetIssue":               func() error { _, err := c.GetIssue("acme", "maitred", 1); return err },
		"GetPullRequest":         func() error { _, err := c.GetPullRequest("acme", "maitred", 1); return err },
		"IssueBlocks":            func() error { _, err := c.IssueBlocks("acme", "maitred", 1); return err },
		"IssueDependencies":      func() error { _, err := c.IssueDependencies("acme", "maitred", 1); return err },
		"ListPullRequestReviews": func() error { _, err := c.ListPullRequestReviews("acme", "maitred", 1); return err },
		"UpdateIssueBody":        func() error { return c.UpdateIssueBody("acme", "maitred", 1, "body") },
	}
	for name, op := range ops {
		err := op()
		if err == nil {
			t.Errorf("%s: want error, got nil", name)
			continue
		}
		apiErr, ok := err.(*APIError)
		if !ok {
			t.Errorf("%s: want *APIError, got %T: %v", name, err, err)
			continue
		}
		if apiErr.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: StatusCode = %d, want 503", name, apiErr.StatusCode)
		}
	}
}

func TestListOpenIssues_Empty(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})

	c := New(srv.URL, "test-token", nil)
	issues, err := c.ListOpenIssues("acme", "maitred")
	if err != nil {
		t.Fatalf("ListOpenIssues: %v", err)
	}
	if issues == nil || len(issues) != 0 {
		t.Errorf("issues = %v, want empty non-nil slice", issues)
	}
}

// TestIssueDependencies_Empty pins the contract the wrap-up draw leans on:
// a blocker listing that succeeded with nothing in it comes back non-nil,
// so a nil listing is a failed read — the distinction between a tracker
// gated by nothing and a tracker whose gate could not be read
// (§forgejo/client/operations, maitred#242 review 2923).
func TestIssueDependencies_Empty(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})

	c := New(srv.URL, "test-token", nil)
	deps, err := c.IssueDependencies("acme", "maitred", 48)
	if err != nil {
		t.Fatalf("IssueDependencies: %v", err)
	}
	if deps == nil || len(deps) != 0 {
		t.Errorf("deps = %v, want empty non-nil slice: callers read nil as a failed read", deps)
	}
}

func TestIssue_NoRepositoryField(t *testing.T) {
	// Single-issue responses for the list endpoints omit nothing, but be
	// defensive: a missing repository object must not panic.
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 1, "title": "t", "state": "open",
			"updated_at": "2026-09-16T13:25:18Z",
		})
	})

	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 1)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if issue.Repository != "" {
		t.Errorf("Repository = %q, want empty", issue.Repository)
	}
	if !reflect.DeepEqual(issue.Labels, []string(nil)) {
		t.Errorf("Labels = %v, want nil", issue.Labels)
	}
}

// testCert is a generated certificate used by the mTLS tests. It keeps the
// parsed certificate and private key so it can sign child certificates.
type testCert struct {
	certPEM []byte
	keyPEM  []byte
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
}

// genTestCert generates a certificate with the given common name, signed by
// parent (or self-signed when parent is nil), valid for 127.0.0.1/localhost
// so it can serve as a test TLS server certificate.
func genTestCert(t *testing.T, cn string, isCA bool, parent *testCert) *testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	var signer *x509.Certificate
	var signingKey any
	if parent == nil {
		signer, signingKey = tmpl, key
	} else {
		signer, signingKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, key.Public(), signingKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &testCert{
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		cert:    parsed,
		key:     key,
	}
}

// writeCertFiles writes a certificate and key PEM to temp files, returning
// their paths.
func writeCertFiles(t *testing.T, c *testCert) (certPath, keyPath string) {
	t.Helper()
	dir := t.TempDir()
	certPath = filepath.Join(dir, "client.crt")
	keyPath = filepath.Join(dir, "client.key")
	if err := os.WriteFile(certPath, c.certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, c.keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestNewClient_Plain(t *testing.T) {
	client, err := NewClient("", "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if client.Transport != nil {
		t.Errorf("Transport = non-nil, want nil for a plain client")
	}
	if client.Timeout != 30*time.Second {
		t.Errorf("Timeout = %v, want 30s", client.Timeout)
	}
}

func TestNewClient_MissingKey(t *testing.T) {
	_, err := NewClient("/nonexistent/cert.pem", "")
	if err == nil {
		t.Error("expected error when only the certificate is set, got nil")
	}
}

func TestNewClient_MissingCert(t *testing.T) {
	_, err := NewClient("", "/nonexistent/key.pem")
	if err == nil {
		t.Error("expected error when only the key is set, got nil")
	}
}

func TestNewClient_BadCertPath(t *testing.T) {
	_, err := NewClient("/nonexistent/cert.pem", "/nonexistent/key.pem")
	if err == nil {
		t.Error("expected error for nonexistent cert/key paths, got nil")
	}
}

func TestNewClient_MTLS_PresentsCertificate(t *testing.T) {
	ca := genTestCert(t, "test-ca", true, nil)
	server := genTestCert(t, "test-server", false, ca)
	clientCert := genTestCert(t, "maitred-client", false, ca)

	certPath, keyPath := writeCertFiles(t, clientCert)
	client, err := NewClient(certPath, keyPath)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", client.Transport)
	}
	if got := len(transport.TLSClientConfig.Certificates); got != 1 {
		t.Fatalf("client certificates = %d, want 1", got)
	}

	// Trust the test server so the handshake can complete (test-only: the
	// real client trusts the Forgejo host via the system CAs).
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(server.certPEM)
	transport.TLSClientConfig.RootCAs = pool

	// A TLS server that requires and verifies a client certificate against
	// the test CA.
	serverCert, err := tls.X509KeyPair(server.certPEM, server.keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(ca.certPEM)
	var presented *x509.Certificate
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) > 0 {
			presented = r.TLS.PeerCertificates[0]
		}
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET %s: %v", srv.URL, err)
	}
	resp.Body.Close()
	if presented == nil {
		t.Fatal("no client certificate presented")
	}
	if presented.Subject.CommonName != "maitred-client" {
		t.Errorf("presented CN = %q, want maitred-client", presented.Subject.CommonName)
	}
}

// TestUpdateIssueBody is the one mutation the client carries: a PATCH whose
// payload is the body and nothing else, so no other field of the issue can
// change (§forgejo/client/the-one-mutation).
func TestUpdateIssueBody(t *testing.T) {
	var body map[string]any
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		_, _ = w.Write([]byte(`{"number": 7}`))
	})
	c := New(srv.URL, "test-token", nil)
	if err := c.UpdateIssueBody("acme", "outcomes", 7, "## Current state\n\nbody\n"); err != nil {
		t.Fatalf("UpdateIssueBody: %v", err)
	}
	if rec.method != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", rec.method)
	}
	if rec.path != "/api/v1/repos/acme/outcomes/issues/7" {
		t.Errorf("path = %q, want /api/v1/repos/acme/outcomes/issues/7", rec.path)
	}
	if rec.auth != "Bearer test-token" {
		t.Errorf("Authorization = %q, want the bearer token", rec.auth)
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	if len(keys) != 1 || keys[0] != "body" {
		t.Errorf("payload keys = %v, want only \"body\": a field the engine has no business changing must not be sent", keys)
	}
	if body["body"] != "## Current state\n\nbody\n" {
		t.Errorf("payload body = %v, want the bytes handed over", body["body"])
	}
}

// TestUpdateIssueBody_RefusalNamesTheStatus: a forge that will not let this
// identity edit an issue body is reported with its status code, which is how the
// deployment learns the write is beyond the account
// (§forgejo/client/errors, §forgejo/reconciliation/the-tracker-block).
func TestUpdateIssueBody_RefusalNamesTheStatus(t *testing.T) {
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"must have Write Issues Unit"}`))
	})
	c := New(srv.URL, "test-token", nil)
	err := c.UpdateIssueBody("acme", "outcomes", 7, "body")
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusForbidden {
		t.Errorf("StatusCode = %d, want 403", apiErr.StatusCode)
	}
}

// TestGetIssue_ClosedAt: the close time the forge reports is the time a chart
// stamps a closed member with; updated_at is never read in its place
// (§forgejo/client/operations, §forgejo/renderer/closed-members).
func TestGetIssue_ClosedAt(t *testing.T) {
	rows := issueJSON(9, "acme/maitred")
	rows["state"] = "closed"
	rows["closed_at"] = "2026-10-05T12:00:00Z"
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(rows)
	})
	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 9)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	want := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	if !issue.ClosedAt.Equal(want) {
		t.Errorf("ClosedAt = %s, want %s", issue.ClosedAt, want)
	}

	open, err := func() (*Issue, error) {
		rows["state"] = "open"
		delete(rows, "closed_at")
		return c.GetIssue("acme", "maitred", 9)
	}()
	if err != nil {
		t.Fatalf("GetIssue(open): %v", err)
	}
	if !open.ClosedAt.IsZero() {
		t.Errorf("an open issue's ClosedAt = %s, want the zero time", open.ClosedAt)
	}
}

// TestGetIssue_LabelColours: the colour the forge reports for each label is the
// stroke hex a chart's class carries, normalised so an agent's or a forge's
// spelling of the same colour is one colour (§forgejo/client/operations,
// §forgejo/renderer/classes-and-strokes).
func TestGetIssue_LabelColours(t *testing.T) {
	rows := issueJSON(11, "acme/maitred")
	rows["labels"] = []map[string]any{
		{"name": "ideation", "color": "5319E7"},
		{"name": "outcome", "color": "#1d76db"},
		{"name": "no-colour"},
		{"name": "ragged", "color": "zzzzzz"},
	}
	srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(rows)
	})
	c := New(srv.URL, "test-token", nil)
	issue, err := c.GetIssue("acme", "maitred", 11)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	for name, want := range map[string]string{"ideation": "#5319e7", "outcome": "#1d76db"} {
		if got := issue.LabelColours[name]; got != want {
			t.Errorf("LabelColours[%q] = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"no-colour", "ragged"} {
		if got, ok := issue.LabelColours[name]; ok {
			t.Errorf("LabelColours[%q] = %q, want the label left out rather than mapped to a colour the forge never reported", name, got)
		}
	}
}

// TestStrokeHex covers the normalisation the strokes pass through: the forge's
// spelling without the '#', an upper-case spelling, and what is no colour at all
// (§forgejo/client/operations).
func TestStrokeHex(t *testing.T) {
	tests := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"0e8a16", "#0e8a16", true},
		{"#0E8A16", "#0e8a16", true},
		{" 0e8a16 ", "#0e8a16", true},
		{"", "", false},
		{"#0e8a1", "", false},
		{"0e8a166", "", false},
		{"gggggg", "", false},
	}
	for _, tt := range tests {
		got, ok := strokeHex(tt.in)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("strokeHex(%q) = %q, %v, want %q, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}

// TestListAllIssues: the stateless listing is the plain issue endpoint
// with the state filter widened to every state the forge names, so the
// outcomes walk sees every issue of a repository, open and closed
// (§forgejo/client/operations, §forgejo/observability/the-outcomes-view).
func TestListAllIssues(t *testing.T) {
	srv, rec := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "1")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			issueJSON(48, "acme/maitred"),
		})
	})

	c := New(srv.URL, "test-token", nil)
	issues, err := c.ListAllIssues("acme", "maitred")
	if err != nil {
		t.Fatalf("ListAllIssues: %v", err)
	}
	if rec.path != "/api/v1/repos/acme/maitred/issues" {
		t.Errorf("path = %q, want /api/v1/repos/acme/maitred/issues", rec.path)
	}
	if got := rec.query.Get("state"); got != "all" {
		t.Errorf("state = %q, want all", got)
	}
	if len(issues) != 1 {
		t.Fatalf("got %d issues, want 1", len(issues))
	}
}
