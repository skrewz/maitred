package forgejo

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"maitred/pkg/queue"
)

// testConfig returns a config with a canned prompt for every action,
// rendering the placeholders so tests can assert on the rendered prompt.
func testConfig() *Config {
	cfg := &Config{Org: "o", ReconcileInterval: 15 * time.Minute, DecomposerIdentity: "decomposer", EngineAccount: "maitred-engine"}
	cfg.Actions = make(map[string]PromptConfig, len(AllActions))
	for _, a := range AllActions {
		cfg.Actions[string(a)] = PromptConfig{
			Prompt:   "action={{.Action}} repo={{.Repo}} kind={{.Kind}} number={{.Number}} issue={{.IssueURL}} pr={{.PRURL}} sender={{.Sender}}",
			Identity: "implementer",
			Timeout:  2 * time.Hour,
		}
	}
	cfg.Reviews = []ReviewLens{{
		// One lens, bob — the reviewing author of the fixtures'
		// reviews — so engine-level fixtures keep the standing the
		// retired single-reviewer rows gave them. Its declared identity
		// is also the name its task runs as
		// (§forgejo/config/review-lenses,
		// §forgejo/config/identity-collapse).
		Identity: "bob",
		Prompt:   "action={{.Action}} repo={{.Repo}} kind={{.Kind}} number={{.Number}} issue={{.IssueURL}} pr={{.PRURL}} sender={{.Sender}}",
		Timeout:  1 * time.Hour,
	}}
	return cfg
}

// testUpdatedAt is the fixture issues' activity revision.
var testUpdatedAt = time.Date(2026, 9, 16, 13, 25, 18, 0, time.UTC)

// testIssue returns a fixture issue in repo o/r.
func testIssue(number int, state string) *Issue {
	return &Issue{
		Number:     number,
		Title:      "issue " + strconv.Itoa(number),
		State:      state,
		Labels:     []string{LabelAgenticAutoMerge},
		UpdatedAt:  testUpdatedAt,
		HTMLURL:    "https://forge.example.com/o/r/issues/" + strconv.Itoa(number),
		Repository: "o/r",
	}
}

// testPR returns a fixture pull request in repo o/r. The engine's
// fixture PRs are agent-authored deliverables, and the merge opt-in is
// the delivered issue's alone: a fixture stands at an approved head
// but waits on a human until the test names its opted-in delivery —
// the pull request's own labels are no seat
// (§forgejo/decisions/merge-gate, s-git/maitred#179,
// s-git/maitred#228). optedInDelivery and the shared fixtures supply
// that delivery where a case reaches the merge row.
func testPR(number int, state string, mergeable bool) *PullRequest {
	return &PullRequest{
		Number:    number,
		Title:     "pr " + strconv.Itoa(number),
		State:     state,
		HeadSHA:   "sha-" + strconv.Itoa(number),
		Mergeable: mergeable,
		UpdatedAt: testUpdatedAt,
		HTMLURL:   "https://forge.example.com/o/r/pulls/" + strconv.Itoa(number),
	}
}

// optedInDelivery registers the fixture PR's delivery: an open work
// item of o/r carrying the agentic-auto-merge label — testIssue's
// own — named on the PR's body through closesIssues, the closing
// grammar the merge opt-in's only seat is read from, so the seat's
// grammar renders in one place and can only drift in one place
// (§forgejo/decisions/merge-gate, s-git/maitred#228).
func optedInDelivery(pr *PullRequest, api *fakeAPI, number int) *PullRequest {
	api.issues[number] = testIssue(number, "open")
	return closesIssues(pr, "o/r#"+strconv.Itoa(number))
}

// authoredPR is testPR with the PR's author set — the field the
// fix-feedback ownership gate reads alongside the configured
// implementer identity (§forgejo/config/implementer-identity).
func authoredPR(number int, state string, mergeable bool, author string) *PullRequest {
	pr := testPR(number, state, mergeable)
	pr.Author = author
	return pr
}

// setImplementerIdentity declares the implementer identity on the
// engine's config, engaging the fix-feedback ownership gate
// (§forgejo/config/implementer-identity).
func setImplementerIdentity(cfg *Config) {
	cfg.ImplementerIdentity = testImplementerIdentity
}

// fakeAPI is a fake Forgejo API for the webhook tests
// (§forgejo/client/operations).
type fakeAPI struct {
	mu      sync.Mutex
	issues  map[int]*Issue
	pulls   map[int]*PullRequest
	reviews map[int][]Review
	blocks  map[int][]Issue
	deps    map[int][]Issue
	err     error
	calls   []string

	// Reconciliation fixtures, keyed by repository name
	// (§forgejo/reconciliation/the-sweep).
	repos         []Repository
	openIssues    map[string][]Issue
	openPulls     map[string][]PullRequest
	listIssuesErr map[string]error
	listPullsErr  map[string]error

	// closedIssues holds each repository's closed rows, served by the
	// outcomes view's stateless listing beside the open ones; allIssuesErr,
	// when it holds an error for a repository, fails only that
	// repository's ListAllIssues — so a test can break the outcomes
	// walk's listing without breaking the sweep's open one
	// (§forgejo/observability/the-outcomes-view).
	closedIssues map[string][]Issue
	allIssuesErr map[string]error

	// listReposErr, when set, fails only ListOrgRepositories — so a
	// test can break the scope listing without breaking the object
	// re-fetches, and vice versa (§forgejo/webhook/the-scope-cache).
	listReposErr error

	// depsErr, when set, fails only IssueDependencies — so a test can
	// break the blockers re-fetch without breaking the object fetches
	// (§forgejo/webhook/re-fetch).
	depsErr error

	// issueBlocksErr, when set, fails only IssueBlocks — so a test can
	// break the connected-issue resolution without breaking the other
	// re-fetches (§forgejo/webhook/re-fetch).
	issueBlocksErr error

	// issueBlocksErrOn, when it holds an error for an issue number,
	// fails only that issue's IssueBlocks read — so a test can break
	// one membership read while the same read elsewhere, say a root's
	// walk of its members, still answers.
	issueBlocksErrOn map[int]error

	// issueDepsErr, when set, fails only IssueDependencies — so a test
	// can break the blocker resolution of the connected issue alone
	// (§forgejo/webhook/re-fetch).
	issueDepsErr error

	// issueDepsErrOn, when it holds an error for an issue number, fails
	// only that issue's IssueDependencies read — so a test can break the
	// blockers of one connected issue while a member's own blocker read
	// still answers (§forgejo/webhook/re-fetch).
	issueDepsErrOn map[int]error

	// comments holds issue comments by issue number, and commentsErr,
	// when set, fails only ListIssueComments — the digest's comment
	// reads (§forgejo/decisions/actionable-state-digest).
	comments    map[int][]Comment
	commentsErr error

	// reviewsErr, when set, fails only ListPullRequestReviews — so a test
	// can break the review listing without breaking the object re-fetches
	// (§forgejo/webhook/re-fetch).
	reviewsErr error

	// writes holds the body of every issue the engine wrote, keyed
	// "repo/number", and writeErr, when set, fails every write the way a
	// forge whose identity may not edit an issue body does. The engine's
	// one mutation is the tracker's current-state block
	// (§forgejo/client/the-one-mutation,
	// §forgejo/reconciliation/the-tracker-block).
	writes   map[string]string
	writeErr error

	// pullErr, when set, fails only GetPullRequest — so a test can break
	// the read of one pull request while the repository's listings still
	// answer (§forgejo/observability/the-outcomes-view).
	pullErr error

	// getIssueErr, when set, fails only GetIssue — so a test can break
	// the resolution of an issue the pull request's body auto-closes
	// without breaking the object re-fetches
	// (§forgejo/webhook/re-fetch, s-git/maitred#180).
	getIssueErr error

	// getIssueErrOn, when it holds an error for an issue number, fails only
	// that issue's GetIssue — so a test can break one object's read while
	// every other read in the same walk still answers
	// (§forgejo/reconciliation/the-tracker-block).
	getIssueErrOn map[int]error

	// GetIssue blocking hooks for the concurrency tests: GetIssue
	// closes getIssueEntered (once) on entry, then waits on
	// blockGetIssue when it is set.
	blockGetIssue   chan struct{}
	getIssueEntered chan struct{}

	// ListOrgRepositories blocking hooks, mirroring the GetIssue ones,
	// for the scope-cache single-flight test.
	blockListRepos   chan struct{}
	listReposEntered chan struct{}
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{
		issues:        map[int]*Issue{},
		pulls:         map[int]*PullRequest{},
		reviews:       map[int][]Review{},
		blocks:        map[int][]Issue{},
		deps:          map[int][]Issue{},
		comments:      map[int][]Comment{},
		openIssues:    map[string][]Issue{},
		openPulls:     map[string][]PullRequest{},
		listIssuesErr: map[string]error{},
		listPullsErr:  map[string]error{},
		closedIssues:  map[string][]Issue{},
		allIssuesErr:  map[string]error{},
		writes:        map[string]string{},
		// The org's repositories default to the one the fixtures live
		// in, maitred-enabled, so the event path's scope test passes
		// unless a test restates the listing (§forgejo/webhook/the-scope-cache).
		repos: []Repository{testRepo("o/r")},
	}
}

func (f *fakeAPI) record(op string) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.mu.Unlock()
}

func (f *fakeAPI) callCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// withIssueURL fills the html_url a test left blank. The real API always
// carries one, and the engine refuses a dispatch whose prompt would name
// no object (§forgejo/config/canned-prompts), so the fakes answer the way
// Forgejo does.
func withIssueURL(owner, repo string, i Issue) Issue {
	if i.HTMLURL == "" {
		i.HTMLURL = "https://forge.example.com/" + owner + "/" + repo + "/issues/" + strconv.Itoa(i.Number)
	}
	return i
}

// withPullURL fills the html_url a test left blank on a pull request.
func withPullURL(owner, repo string, pr PullRequest) PullRequest {
	if pr.HTMLURL == "" {
		pr.HTMLURL = "https://forge.example.com/" + owner + "/" + repo + "/pulls/" + strconv.Itoa(pr.Number)
	}
	return pr
}

func (f *fakeAPI) GetIssue(owner, repo string, number int) (*Issue, error) {
	f.record("GetIssue:" + repo + "/" + strconv.Itoa(number))
	if f.getIssueEntered != nil {
		select {
		case <-f.getIssueEntered:
		default:
			close(f.getIssueEntered)
		}
	}
	if f.blockGetIssue != nil {
		<-f.blockGetIssue
	}
	if f.getIssueErr != nil {
		return nil, f.getIssueErr
	}
	if err := f.getIssueErrOn[number]; err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	issue, ok := f.issues[number]
	if !ok {
		return nil, &APIError{StatusCode: http.StatusNotFound, Message: "issue not found"}
	}
	filled := withIssueURL(owner, repo, *issue)
	// A body the engine wrote is the body a later read returns, the way
	// the forge does it, so a second sweep finds the block already in
	// place rather than rewriting it forever
	// (§forgejo/reconciliation/the-tracker-block).
	if body, ok := f.writtenBody(repo, number); ok {
		filled.Body = body
	}
	return &filled, nil
}

func (f *fakeAPI) GetPullRequest(owner, repo string, number int) (*PullRequest, error) {
	f.record("GetPullRequest:" + repo + "/" + strconv.Itoa(number))
	if f.err != nil {
		return nil, f.err
	}
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	pr, ok := f.pulls[number]
	if !ok {
		return nil, &APIError{StatusCode: http.StatusNotFound, Message: "pull request not found"}
	}
	filled := withPullURL(owner, repo, *pr)
	return &filled, nil
}

func (f *fakeAPI) ListOrgRepositories(org string) ([]Repository, error) {
	f.record("ListOrgRepositories:" + org)
	if f.listReposEntered != nil {
		select {
		case <-f.listReposEntered:
		default:
			close(f.listReposEntered)
		}
	}
	if f.blockListRepos != nil {
		<-f.blockListRepos
	}
	// Deliberately not consulting f.err: the global error models a
	// failing object re-fetch, which must leave the scope listing
	// healthy so scope-tested deliveries still reach refetch.
	if f.listReposErr != nil {
		return nil, f.listReposErr
	}
	return f.repos, nil
}

func (f *fakeAPI) ListOpenIssues(owner, repo string) ([]Issue, error) {
	f.record("ListOpenIssues:" + repo)
	if f.err != nil {
		return nil, f.err
	}
	if err, ok := f.listIssuesErr[repo]; ok {
		return nil, err
	}
	out := make([]Issue, 0, len(f.openIssues[repo]))
	for _, i := range f.openIssues[repo] {
		out = append(out, withIssueURL(owner, repo, i))
	}
	return out, nil
}

// ListAllIssues is the stateless listing the outcomes view's walk
// reads: every row of both fixtures, the way a forge answers state=all.
// A test naming one issue in both fixtures hands that row twice, the way
// paging a shifted ordering can hand one row on two pages
// (§forgejo/observability/the-outcomes-view).
func (f *fakeAPI) ListAllIssues(owner, repo string) ([]Issue, error) {
	f.record("ListAllIssues:" + repo)
	if f.err != nil {
		return nil, f.err
	}
	if err, ok := f.allIssuesErr[repo]; ok {
		return nil, err
	}
	out := make([]Issue, 0, len(f.openIssues[repo])+len(f.closedIssues[repo]))
	for _, i := range f.openIssues[repo] {
		out = append(out, withIssueURL(owner, repo, i))
	}
	for _, i := range f.closedIssues[repo] {
		out = append(out, withIssueURL(owner, repo, i))
	}
	return out, nil
}

func (f *fakeAPI) ListOpenPullRequests(owner, repo string) ([]PullRequest, error) {
	f.record("ListOpenPullRequests:" + repo)
	if f.err != nil {
		return nil, f.err
	}
	if err, ok := f.listPullsErr[repo]; ok {
		return nil, err
	}
	out := make([]PullRequest, 0, len(f.openPulls[repo]))
	for _, pr := range f.openPulls[repo] {
		out = append(out, withPullURL(owner, repo, pr))
	}
	return out, nil
}

func (f *fakeAPI) ListPullRequestReviews(owner, repo string, number int) ([]Review, error) {
	f.record("ListPullRequestReviews:" + repo + "/" + strconv.Itoa(number))
	if f.err != nil {
		return nil, f.err
	}
	if f.reviewsErr != nil {
		return nil, f.reviewsErr
	}
	return f.reviews[number], nil
}

func (f *fakeAPI) IssueBlocks(owner, repo string, number int) ([]Issue, error) {
	f.record("IssueBlocks:" + repo + "/" + strconv.Itoa(number))
	if f.issueBlocksErr != nil {
		return nil, f.issueBlocksErr
	}
	if err := f.issueBlocksErrOn[number]; err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	// A read that succeeded and found nothing returns no rows rather than
	// no slice, the way the client's batch listing does and the way the
	// sibling IssueDependencies fake already answers: a nil result then
	// means a read that failed, which is a fact callers can act on
	// (§forgejo/client/operations).
	if rows := f.blocks[number]; rows != nil {
		return rows, nil
	}
	return []Issue{}, nil
}

func (f *fakeAPI) IssueDependencies(owner, repo string, number int) ([]Issue, error) {
	f.record("IssueDependencies:" + repo + "/" + strconv.Itoa(number))
	if f.issueDepsErr != nil {
		return nil, f.issueDepsErr
	}
	if err := f.issueDepsErrOn[number]; err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.depsErr != nil {
		return nil, f.depsErr
	}
	// A read that succeeded and found nothing returns no rows rather than
	// no slice, the way the client's batch listing does: a nil result then
	// means a read that failed, which is a fact callers can act on
	// (§forgejo/client/operations).
	if rows := f.deps[number]; rows != nil {
		return rows, nil
	}
	return []Issue{}, nil
}

func (f *fakeAPI) ListIssueComments(owner, repo string, number int) ([]Comment, error) {
	f.record("Comments:" + repo + "/" + strconv.Itoa(number))
	if f.commentsErr != nil {
		return nil, f.commentsErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.comments[number], nil
}

// UpdateIssueBody is the engine's one mutation: the fake records the body it
// was handed under "repo/number" and lands it on the row a later GetIssue
// returns, the way the forge does, so a test can watch a second sweep find the
// block already in place (§forgejo/reconciliation/the-tracker-block).
func (f *fakeAPI) UpdateIssueBody(owner, repo string, number int, body string) error {
	f.record("UpdateIssueBody:" + repo + "/" + strconv.Itoa(number))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	if f.err != nil {
		return f.err
	}
	if f.writes == nil {
		f.writes = map[string]string{}
	}
	f.writes[repo+"/"+strconv.Itoa(number)] = body
	return nil
}

// writtenBody is the body the fake last landed on an issue, and whether any
// write reached it at all.
func (f *fakeAPI) writtenBody(repo string, number int) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, ok := f.writes[repo+"/"+strconv.Itoa(number)]
	return body, ok
}

// writeCount is how many issues the engine wrote — one per tracker, and per
// nothing else (§forgejo/reconciliation/the-tracker-block).
func (f *fakeAPI) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// fakeQueue is a fake queue provider for the webhook tests.
type fakeQueue struct {
	mu    sync.Mutex
	tasks []*queue.Task
	err   error
	// api, when set, is the fake the engine's calls were made against.
	// Queueing a task is an engine action like any other, so it joins
	// that one ordered log: whether a write came before a dispatch is
	// one index in one log, not a second clock to read
	// (§forgejo/observability/the-decision-log).
	api *fakeAPI
}

func (q *fakeQueue) AddTask(task *queue.Task) error {
	q.mu.Lock()
	if q.err != nil {
		q.mu.Unlock()
		return q.err
	}
	q.tasks = append(q.tasks, task)
	api := q.api
	q.mu.Unlock()
	if api != nil {
		api.record("AddTask:" + task.Title)
	}
	return nil
}

func (q *fakeQueue) all() []*queue.Task {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]*queue.Task, len(q.tasks))
	copy(out, q.tasks)
	return out
}

// newTestEngine builds an engine over a fresh fake API, queue, and store.
func newTestEngine(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store) {
	t.Helper()
	api := newFakeAPI()
	// The queue records into the API's ordered log, so a test reading an
	// ordering reads one log rather than two.
	q := &fakeQueue{api: api}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return eng, api, q, store
}

// stampAtState records that action landed for ev's object at the digest
// the engine derives under that object's state, at the moment given — the
// test states the event, the derivation stays the declaration's
// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention).
func stampAtState(t *testing.T, eng *Engine, ev Event, action Action, subject string, at time.Time) {
	t.Helper()
	ev, st, err := eng.refetch(ev)
	if err != nil {
		t.Fatalf("refetch for the stamp: %v", err)
	}
	rev := digestFor(action, ev, st)
	if subject != "" {
		rev = digestForSubject(action, subject, ev, st)
	}
	eng.stampReFireAt(ev.KeyOf(), action, subject, rev, at)
}

// sign computes the hex HMAC-SHA256 of body under secret, the format
// Forgejo sends in X-Forgejo-Signature.
func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// issuePayload builds a minimal all-events payload for an issue event.
func issuePayload(repo string, number int, action string) map[string]any {
	return map[string]any{
		"action":     action,
		"repository": map[string]any{"full_name": repo},
		"issue":      map[string]any{"number": number},
		"sender":     map[string]any{"login": "alice"},
	}
}

// prPayload builds a minimal all-events payload for a pull request
// event, sent by carol (neither the PR author nor the reviewing author
// bob).
func prPayload(repo string, number int, action string) map[string]any {
	return map[string]any{
		"action":       action,
		"repository":   map[string]any{"full_name": repo},
		"pull_request": map[string]any{"number": number},
		"sender":       map[string]any{"login": "carol"},
	}
}

// signedRequest builds a signed POST for the webhook route.
func signedRequest(t *testing.T, secret, eventType, action string, payload map[string]any) *http.Request {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	if eventType != "" {
		req.Header.Set(HeaderEventType, eventType)
	}
	req.Header.Set(HeaderSignature, sign(secret, body))
	return req
}

// serve runs one delivery through the handler and returns the recorder.
func serve(t *testing.T, h *Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandler_AcceptsValidSignature(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 1 {
		t.Errorf("got %d tasks, want 1", len(q.all()))
	}
}

func TestHandler_RejectsInvalidSignature(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	rec := serve(t, h, signedRequest(t, "wrong-secret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched despite invalid signature")
	}
	if len(api.calls) != 0 {
		t.Errorf("client called despite invalid signature: %v", api.calls)
	}
}

func TestHandler_RejectsMissingSignature(t *testing.T) {
	eng, _, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)

	body, _ := json.Marshal(issuePayload("o/r", 7, "opened"))
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	req.Header.Set(HeaderEventType, "issues")
	rec := serve(t, h, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched despite missing signature")
	}
}

func TestHandler_RejectsNonPOST(t *testing.T) {
	eng, _, _, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)

	req := httptest.NewRequest(http.MethodGet, WebhookPath, nil)
	rec := serve(t, h, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}

func TestHandler_RejectsOversizedBody(t *testing.T) {
	eng, _, _, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)

	body := make([]byte, maxWebhookBodySize+1)
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	req.Header.Set(HeaderSignature, sign("s3cret", body))
	req.Header.Set(HeaderEventType, "issues")
	rec := serve(t, h, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
}

func TestHandler_IgnoresUnmappedEvents(t *testing.T) {
	ignored := []struct {
		eventType string
		action    string
	}{
		{"push", ""},
		{"create", ""},
		{"delete", ""},
		{"fork", ""},
		{"release", ""},
		{"wiki", ""},
		{"package", ""},
		{"workflow_run", ""},
		{"issue_assign", "created"},
		{"issue_milestone", "created"},
		{"issue_comment", "edited"},
		{"issues", "reopened"},
		{"issues", "deleted"},
		{"pull_request", "reopened"},
		{"pull_request", "edited"},
		{"pull_request_comment", "deleted"},
		{"pull_request_assign", "created"},
		{"pull_request_label", "labeled"},
		{"pull_request_milestone", "created"},
		{"pull_request_review_request", "created"},
		{"", "opened"}, // missing event type header
	}

	for _, tc := range ignored {
		t.Run(tc.eventType+"/"+tc.action, func(t *testing.T) {
			eng, api, q, _ := newTestEngine(t)
			h := NewHandler(eng, "s3cret", nil)
			api.issues[7] = testIssue(7, "open")

			var payload map[string]any
			if strings.HasPrefix(tc.eventType, "pull_request") || tc.eventType == "" {
				payload = prPayload("o/r", 9, tc.action)
			} else {
				payload = issuePayload("o/r", 7, tc.action)
			}
			rec := serve(t, h, signedRequest(t, "s3cret", tc.eventType, tc.action, payload))
			if rec.Code != http.StatusNoContent {
				t.Errorf("status = %d, want 204", rec.Code)
			}
			if len(api.calls) != 0 {
				t.Errorf("client called for ignored event: %v", api.calls)
			}
			if len(q.all()) != 0 {
				t.Errorf("task dispatched for ignored event")
			}
		})
	}
}

func TestHandler_MapsAndDecides(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		action    string
		payload   map[string]any
		setup     func(api *fakeAPI)
		// configure adjusts the engine's config for the case;
		// nil keeps testConfig's defaults.
		configure func(cfg *Config)
		want      Action // empty: no dispatch
	}{
		{
			name:      "issue opened, unblocked",
			eventType: "issues", action: "opened",
			payload: issuePayload("o/r", 7, "opened"),
			setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			want:    ActionImplement,
		},
		{
			name:      "issue edited",
			eventType: "issues", action: "edited",
			payload: issuePayload("o/r", 7, "edited"),
			setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			want:    ActionReassess,
		},
		{
			name:      "issue labels changed",
			eventType: "issue_label", action: "label_updated",
			payload: issuePayload("o/r", 7, "label_updated"),
			setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			want:    ActionReassess,
		},
		{
			name:      "issue commented",
			eventType: "issue_comment", action: "created",
			payload: issuePayload("o/r", 7, "created"),
			setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			want:    ActionReassess,
		},
		{
			name:      "issue opened, open blocker",
			eventType: "issues", action: "opened",
			payload: issuePayload("o/r", 7, "opened"),
			setup: func(api *fakeAPI) {
				api.issues[7] = testIssue(7, "open")
				api.deps[7] = []Issue{*testIssue(10, "open")}
			},
			want: "",
		},
		{
			name:      "issue edited, open blocker",
			eventType: "issues", action: "edited",
			payload: issuePayload("o/r", 7, "edited"),
			setup: func(api *fakeAPI) {
				api.issues[7] = testIssue(7, "open")
				api.deps[7] = []Issue{*testIssue(10, "open")}
			},
			want: "",
		},
		{
			name:      "issue labels changed, closed blockers only",
			eventType: "issue_label", action: "label_updated",
			payload: issuePayload("o/r", 7, "label_updated"),
			setup: func(api *fakeAPI) {
				api.issues[7] = testIssue(7, "open")
				api.deps[7] = []Issue{*testIssue(10, "closed")}
			},
			want: ActionReassess,
		},
		{
			name:      "PR opened, mergeable",
			eventType: "pull_request", action: "opened",
			payload: prPayload("o/r", 9, "opened"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", true) },
			want:    ActionReview,
		},
		{
			name:      "PR opened, not mergeable",
			eventType: "pull_request", action: "opened",
			payload: prPayload("o/r", 9, "opened"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", false) },
			want:    ActionRebase,
		},
		{
			// Nothing on the open path decides a merge, so nothing there
			// reads the graph: a PR opened against work whose forest is not
			// yet commissioned is reviewed like any other, and the merge
			// gate is where it stops (§forgejo/decisions/commissioning,
			// §forgejo/decisions/merge-gate, s-git/maitred#151).
			name:      "PR opened, connected issue blocked by an open ideation issue",
			eventType: "pull_request", action: "opened",
			payload: prPayload("o/r", 9, "opened"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.blocks[9] = []Issue{*testIssue(4, "open")}
				ideation := testIssue(1, "open")
				ideation.Labels = []string{LabelIdeation}
				api.deps[4] = []Issue{*ideation}
			},
			want: ActionReview,
		},
		{
			name:      "PR opened, not mergeable and blocked by an open ideation issue",
			eventType: "pull_request", action: "opened",
			payload: prPayload("o/r", 9, "opened"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", false)
				api.blocks[9] = []Issue{*testIssue(4, "open")}
				ideation := testIssue(1, "open")
				ideation.Labels = []string{LabelIdeation}
				api.deps[4] = []Issue{*ideation}
			},
			want: ActionRebase,
		},
		{
			name:      "PR opened, connected issue blocked only by a closed ideation issue",
			eventType: "pull_request", action: "opened",
			payload: prPayload("o/r", 9, "opened"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.blocks[9] = []Issue{*testIssue(4, "open")}
				ideation := testIssue(1, "closed")
				ideation.Labels = []string{LabelIdeation}
				api.deps[4] = []Issue{*ideation}
			},
			want: ActionReview,
		},
		{
			name:      "PR synced, no reviews",
			eventType: "pull_request_sync", action: "synchronized",
			payload: prPayload("o/r", 9, "synchronized"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", true) },
			want:    ActionReview,
		},
		{
			name:      "PR synced, reviews exist",
			eventType: "pull_request_sync", action: "synchronized",
			payload: prPayload("o/r", 9, "synchronized"),
			// The sync re-fires only the lenses whose approval the push
			// invalidated; here the head moved and bob's approval
			// stands at the old revision
			// (§forgejo/decisions/review-lenses).
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-old"}}
			},
			want: ActionReview,
		},
		{
			name:      "PR synced by the reviewing author, hold off",
			eventType: "pull_request_sync", action: "synchronized",
			payload: func() map[string]any {
				p := prPayload("o/r", 9, "synchronized")
				p["sender"] = map[string]any{"login": "bob"}
				return p
			}(),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
			},
			want: "",
		},
		{
			name:      "PR reviewed, approved",
			eventType: "pull_request_review_approved", action: "approved",
			payload: prPayload("o/r", 9, "approved"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = optedInDelivery(testPR(9, "open", true), api, 4)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
			},
			want: ActionMergeOrWait,
		},
		{
			// The gate that stops this merge is the merge gate: the PR
			// stays open, nothing is closed, and the hold-off names the
			// blocker (§forgejo/decisions/merge-gate, s-git/maitred#151).
			name:      "PR reviewed, approved but the connected issue is blocked by an open ideation issue",
			eventType: "pull_request_review_approved", action: "approved",
			payload: prPayload("o/r", 9, "approved"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				// Opted in through the delivered issue: what holds this
				// merge off is the gate, not the missing opt-in
				// (§forgejo/decisions/merge-gate, s-git/maitred#228).
				api.pulls[9].Body = "Delivers issue 4.\n\nFixes #4"
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
				api.blocks[9] = []Issue{*testIssue(4, "open")}
				ideation := testIssue(1, "open")
				ideation.Labels = []string{LabelIdeation}
				api.deps[4] = []Issue{*ideation}
			},
			want: "",
		},
		{
			name:      "PR reviewed, approved, connected issue blocked only by a closed ideation issue",
			eventType: "pull_request_review_approved", action: "approved",
			payload: prPayload("o/r", 9, "approved"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.pulls[9].Body = "Delivers issue 4.\n\nFixes #4" // the opt-in's seat (§merge-gate, s-git/maitred#228)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
				api.blocks[9] = []Issue{*testIssue(4, "open")}
				ideation := testIssue(1, "closed")
				ideation.Labels = []string{LabelIdeation}
				api.deps[4] = []Issue{*ideation}
			},
			want: ActionMergeOrWait,
		},
		{
			name:      "PR reviewed, rejected",
			eventType: "pull_request_review_rejected", action: "rejected",
			payload: prPayload("o/r", 9, "rejected"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewChangesRequested, CommitID: "sha-9"}}
			},
			want: ActionFixFeedback,
		},
		{
			// The ownership gate's wiring at engine level: config
			// → state → decision → (no) dispatch. The fixtures
			// above leave the identity unset, so their fix-feedback
			// rows pass on the gate's inert branch; these rows pin
			// that a dropped or unparsed identity cannot silently
			// restore the churn this gate exists to stop
			// (§forgejo/config/implementer-identity,
			// §forgejo/decisions/loop-prevention).
			name:      "PR reviewed, rejected on a PR not authored by the configured implementer identity",
			eventType: "pull_request_review_rejected", action: "rejected",
			payload:   prPayload("o/r", 9, "rejected"),
			configure: setImplementerIdentity,
			setup: func(api *fakeAPI) {
				api.pulls[9] = authoredPR(9, "open", true, "dave")
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewChangesRequested, CommitID: "sha-9"}}
			},
			want: "",
		},
		{
			name:      "PR reviewed, rejected on a PR authored by the configured implementer identity",
			eventType: "pull_request_review_rejected", action: "rejected",
			payload:   prPayload("o/r", 9, "rejected"),
			configure: setImplementerIdentity,
			setup: func(api *fakeAPI) {
				api.pulls[9] = authoredPR(9, "open", true, testImplementerIdentity)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewChangesRequested, CommitID: "sha-9"}}
			},
			want: ActionFixFeedback,
		},
		{
			name:      "PR reviewed, comment, hold off",
			eventType: "pull_request_review_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: "COMMENT", CommitID: "sha-9"}}
			},
			want: "",
		},
		{
			name:      "PR closed, not merged",
			eventType: "pull_request", action: "closed",
			payload: prPayload("o/r", 9, "closed"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "closed", true) },
			want:    "",
		},
		{
			// A comment on a PR decides as the reconcile sweep does
			// (§forgejo/decisions/transition-table).
			name:      "PR commented, standing at an approved review",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = optedInDelivery(testPR(9, "open", true), api, 4)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9", SubmittedAt: testUpdatedAt}}
			},
			want: ActionMergeOrWait,
		},
		{
			name:      "PR commented, standing at a changes-requested review",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewChangesRequested, CommitID: "sha-9", SubmittedAt: testUpdatedAt}}
			},
			want: ActionFixFeedback,
		},
		{
			// The same wiring on the comment path, which decides
			// as the reconcile sweep does
			// (§forgejo/decisions/transition-table).
			name:      "PR commented, standing at a changes-requested review on a PR not authored by the configured implementer identity",
			eventType: "pull_request_comment", action: "created",
			payload:   prPayload("o/r", 9, "created"),
			configure: setImplementerIdentity,
			setup: func(api *fakeAPI) {
				api.pulls[9] = authoredPR(9, "open", true, "dave")
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewChangesRequested, CommitID: "sha-9", SubmittedAt: testUpdatedAt}}
			},
			want: "",
		},
		{
			name:      "PR commented, standing at a comment review",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewComment, CommitID: "sha-9", SubmittedAt: testUpdatedAt}}
			},
			want: ActionFixFeedback,
		},
		{
			name:      "PR commented, no reviews",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", true) },
			want:    ActionReview,
		},
		{
			name:      "PR commented, not mergeable",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", false) },
			want:    ActionRebase,
		},
		{
			name:      "PR commented, closed on re-fetch, hold off",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "closed", true) },
			want:    "",
		},
		{
			name:      "PR commented, latest review predates the head",
			eventType: "pull_request_comment", action: "created",
			payload: prPayload("o/r", 9, "created"),
			setup: func(api *fakeAPI) {
				api.pulls[9] = testPR(9, "open", true)
				api.reviews[9] = []Review{{Author: "bob", Event: ReviewComment, CommitID: "stale-sha", SubmittedAt: testUpdatedAt}}
			},
			want: ActionReview,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, _ := newTestEngine(t)
			h := NewHandler(eng, "s3cret", nil)
			if tc.configure != nil {
				tc.configure(eng.cfg)
			}
			tc.setup(api)

			rec := serve(t, h, signedRequest(t, "s3cret", tc.eventType, tc.action, tc.payload))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			tasks := q.all()
			if tc.want == "" {
				if len(tasks) != 0 {
					t.Fatalf("got %d tasks, want none: %+v", len(tasks), tasks)
				}
				return
			}
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1", len(tasks))
			}
			if !strings.Contains(tasks[0].Prompt, "action="+string(tc.want)) {
				t.Errorf("prompt = %q, want it to carry action %s", tasks[0].Prompt, tc.want)
			}
		})
	}
}

// TestHandler_IssueActivity_FetchesBlockers pins that the activity
// path fetches the issue's blockers — the re-fetch the blocked-issue
// hold-off needs — exactly once per delivery (§forgejo/webhook/re-fetch,
// §forgejo/decisions/transition-table).
func TestHandler_IssueActivity_FetchesBlockers(t *testing.T) {
	for _, tc := range []struct {
		eventType string
		action    string
	}{
		{"issues", "edited"},
		{"issue_label", "label_updated"},
		{"issue_comment", "created"},
	} {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		api.issues[7] = testIssue(7, "open")

		serve(t, h, signedRequest(t, "s3cret", tc.eventType, tc.action, issuePayload("o/r", 7, tc.action)))
		if n := api.callCount("IssueDependencies:r/7"); n != 1 {
			t.Errorf("%s/%s: IssueDependencies called %d times, want 1", tc.eventType, tc.action, n)
		}
		if len(q.all()) != 1 {
			t.Errorf("%s/%s: unblocked issue dispatched %d tasks, want 1 reassess", tc.eventType, tc.action, len(q.all()))
		}
	}
}

// TestHandler_IssueActivity_BlockersFetchFailureHoldsOff pins that a
// failing blockers read never reaches the decision as "no blockers":
// the re-fetch fails, so nothing dispatches and no watermark is
// recorded; the reconciliation sweep re-derives
// (§forgejo/webhook/the-pipeline, §forgejo/webhook/re-fetch).
func TestHandler_IssueActivity_BlockersFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.depsErr = errors.New("dependencies endpoint down")

	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	if n := api.callCount("IssueDependencies:r/7"); n == 0 {
		t.Error("the failing blockers read was never reached")
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("dispatched %d tasks after the blockers read failed: %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil || w != nil {
		t.Errorf("watermark recorded after the hold-off: %v, %v", w, err)
	}
}

// TestHandler_IssueActivity_FetchesComments pins which paths of one
// issue re-fetch read the comments: the three whose row can derive
// reassess's digest — an edit, a label change, a comment — read them
// exactly once, the opened path reads none, and the sweep's silence is
// pinned where the sweep itself runs, in
// TestReconcile_CatchesMissedIssueOpened (§forgejo/webhook/re-fetch,
// §forgejo/decisions/actions, s-git/maitred#262).
func TestHandler_IssueActivity_FetchesComments(t *testing.T) {
	for _, tc := range []struct {
		eventType string
		action    string
		wantReads int
	}{
		{"issues", "edited", 1},
		{"issue_label", "label_updated", 1},
		{"issue_comment", "created", 1},
		{"issues", "opened", 0},
	} {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		api.issues[7] = testIssue(7, "open")
		api.comments[7] = []Comment{{Author: "alice", Body: "and add this too"}}

		serve(t, h, signedRequest(t, "s3cret", tc.eventType, tc.action, issuePayload("o/r", 7, tc.action)))
		if n := api.callCount("Comments:r/7"); n != tc.wantReads {
			t.Errorf("%s/%s: ListIssueComments called %d times, want %d", tc.eventType, tc.action, n, tc.wantReads)
		}
		if len(q.all()) != 1 {
			t.Errorf("%s/%s: dispatched %d tasks, want 1", tc.eventType, tc.action, len(q.all()))
		}
	}
}

// TestHandler_IssueActivity_CommentsFetchFailureHoldsOff pins that a
// failing comment read never reaches the decision as "no comments":
// the re-fetch fails, so nothing dispatches and no watermark is
// recorded, exactly as for the blockers beside it
// (§forgejo/webhook/re-fetch, §forgejo/decisions/actions,
// s-git/maitred#262).
func TestHandler_IssueActivity_CommentsFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.commentsErr = errors.New("comments endpoint down")

	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	if n := api.callCount("Comments:r/7"); n == 0 {
		t.Error("the failing comment read was never reached")
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("dispatched %d tasks after the comment read failed: %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil || w != nil {
		t.Errorf("watermark recorded after the hold-off: %v, %v", w, err)
	}
}

// TestHandler_Reassess_ExcludedAuthorDispatchesNothing pins the
// acceptance that a comment authored by the account `engine_account`
// names dispatches nothing and records no dispatch — the comment folds
// no fact, and a row that paced it instead would re-fire for as long as
// the issue stands (§forgejo/decisions/actions,
// s-git/maitred#262).
func TestHandler_Reassess_ExcludedAuthorDispatchesNothing(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.comments[7] = []Comment{{Author: "maitred-engine", Body: "my own report"}}
	payload := issuePayload("o/r", 7, "created")
	payload["sender"] = map[string]any{"login": "maitred-engine"}

	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", payload))
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("dispatched %d tasks for a comment the declaration excludes: %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil || w != nil {
		t.Errorf("watermark recorded after the hold-off: %v, %v", w, err)
	}
}

// TestHandler_Reassess_CommentWithAnotherInputDispatchesOnce pins the
// acceptance that a comment landing in the same moment as an edit
// dispatches one task, not two: both deliveries answer with one digest,
// and the re-fire bound spaces the second
// (§forgejo/decisions/actions, §forgejo/reconciliation/the-state-is-the-watermark,
// s-git/maitred#262).
func TestHandler_Reassess_CommentWithAnotherInputDispatchesOnce(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.comments[7] = []Comment{{Author: "alice", Body: "and add this too"}}

	serve(t, h, signedRequest(t, "s3cret", "issues", "edited", issuePayload("o/r", 7, "edited")))
	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	if tasks := q.all(); len(tasks) != 1 {
		t.Errorf("dispatched %d tasks for one moved state, want 1: %+v", len(tasks), tasks)
	}
}

// TestHandler_Reassess_CommentMovesTheStateAlone pins that the comment
// is what fires the row: at a digest a prior dispatch already records,
// the comment alone moves it, so the row fires inside the interval the
// re-fire bound would otherwise hold it to
// (§forgejo/decisions/actions, s-git/maitred#262).
func TestHandler_Reassess_CommentMovesTheStateAlone(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	serve(t, h, signedRequest(t, "s3cret", "issues", "edited", issuePayload("o/r", 7, "edited")))
	api.comments[7] = []Comment{{Author: "alice", Body: "and add this too"}}
	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	if tasks := q.all(); len(tasks) != 2 {
		t.Errorf("dispatched %d tasks for two states, want 2: %+v", len(tasks), tasks)
	}
}

// TestHandler_Reassess_RepeatedCommentMovesTheDigest pins that a comment
// repeating an earlier one’s text word for word still dispatches: a
// thread is append-only, so how many comments it holds is a fact the fold
// states, and a row the sweep never re-reaches must not fall quiet on the
// delivery that asked for it (§forgejo/decisions/actions,
// s-git/maitred#262).
func TestHandler_Reassess_RepeatedCommentMovesTheDigest(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.comments[7] = []Comment{{Author: "alice", Body: "any update?"}}

	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	api.comments[7] = []Comment{{Author: "alice", Body: "any update?"}, {Author: "alice", Body: "any update?"}}
	serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
	if tasks := q.all(); len(tasks) != 2 {
		t.Errorf("dispatched %d tasks for a thread of two counted comments, want 2: %+v", len(tasks), tasks)
	}
}

// TestHandler_Reassess_DescriptionEditMovesTheDigest pins that an edit
// whose only change is the issue's description dispatches: the
// description stands among reassess's declared inputs, so a reworded ask
// moves the digest the row is keyed on instead of going quiet until some
// other input happens to move (s-git/maitred#262).
func TestHandler_Reassess_DescriptionEditMovesTheDigest(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	serve(t, h, signedRequest(t, "s3cret", "issues", "edited", issuePayload("o/r", 7, "edited")))
	reworded := *api.issues[7]
	reworded.Body = "do something else entirely"
	api.issues[7] = &reworded
	serve(t, h, signedRequest(t, "s3cret", "issues", "edited", issuePayload("o/r", 7, "edited")))
	if tasks := q.all(); len(tasks) != 2 {
		t.Errorf("dispatched %d tasks for two descriptions, want 2: %+v", len(tasks), tasks)
	}
}

// TestHandler_PRComment_FiresNoIssuePathAction pins that a comment on a
// connected pull request is decided by the pull-request rows: the issue
// path reads no issue's comments and dispatches no `reassess` for it
// (§forgejo/decisions/transition-table, s-git/maitred#262).
func TestHandler_PRComment_FiresNoIssuePathAction(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.issues[7] = testIssue(7, "open")

	serve(t, h, signedRequest(t, "s3cret", "pull_request_comment", "created", prPayload("o/r", 9, "created")))
	if n := api.callCount("Comments:r/7"); n != 0 {
		t.Errorf("the pull-request path read an issue's comments %d time(s), want none", n)
	}
	for _, task := range q.all() {
		if strings.Contains(task.Prompt, "action=reassess") {
			t.Errorf("a pull request's comment dispatched reassess: %+v", task)
		}
	}
}

// slotIsDigest reports whether a watermark slot records the digest of a
// declaration rather than the raw revision a forge reported: a digest is
// SHA-256, so 64 hex characters, where the fixtures' forge revisions are
// shorter shas (§forgejo/state/watermark, §forgejo/decisions/inputs,
// s-git/maitred#260).
func slotIsDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// TestHandler_PROpened_BlockedConnectedIssueDispatchesReview pins the
// retired rejection's absence end to end: a PR opened against a work
// item that is blocked by an open ideation issue is not closed by the
// engine — the client holds no close-a-PR verb at all — it is reviewed
// as any other PR would be, and the decision log records the review
// (§forgejo/decisions/transition-table, s-git/maitred#151).
func TestHandler_PROpened_BlockedConnectedIssueDispatchesReview(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	ideation := testIssue(1, "open")
	ideation.Labels = []string{LabelIdeation}
	api.deps[4] = []Issue{*ideation}

	serve(t, h, signedRequest(t, "s3cret", "pull_request", "opened", prPayload("o/r", 9, "opened")))
	if len(q.all()) != 1 || !strings.Contains(q.all()[0].Prompt, "action="+string(ActionReview)) {
		t.Fatalf("want one review dispatch, got %+v", q.all())
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Subjects["bob"].Action != string(ActionReview) || !slotIsDigest(w.Subjects["bob"].Revision) {
		t.Errorf("watermark = %+v, want a subject slot for the lens review at the digest of the inputs the review action declares", w)
	}
}

// TestHandler_PROpened_DoesNotFetchConnectedIssues: the open path
// dispatches no merge, so it grows no gate read — the hop it used to
// perform served only the retired rejection
// (§forgejo/webhook/re-fetch, s-git/maitred#151).
func TestHandler_PROpened_DoesNotFetchConnectedIssues(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	ideation := testIssue(1, "open")
	ideation.Labels = []string{LabelIdeation}
	api.deps[4] = []Issue{*ideation}

	serve(t, h, signedRequest(t, "s3cret", "pull_request", "opened", prPayload("o/r", 9, "opened")))
	if n := api.callCount("IssueBlocks"); n != 0 {
		t.Errorf("IssueBlocks called %d time(s) on PR opened, want 0: the gate hop is PR reviewed, PR commented and the sweep, not an open", n)
	}
	if n := api.callCount("IssueDependencies"); n != 0 {
		t.Errorf("IssueDependencies called %d time(s) on PR opened, want 0: one hop per connected issue belongs to the paths that may merge", n)
	}
}

// TestHandler_PRReviewed_ResolvesEveryConnectedIssue pins the re-fetch
// surface when a PR blocks several non-PR issues: every non-PR entry is
// resolved with its blockers — one hop each, once per issue — so the
// merge gate's decision cannot depend on the order the API returned the
// relationships in (§forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_ResolvesEveryConnectedIssue(t *testing.T) {
	eng, api, q, _, log := mergeGateFixtures(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos() // the second repository is admitted, so its rows are read
	first := testIssue(4, "open")
	second := testIssue(5, "open")
	second.Repository = "o/outcomes"
	api.blocks[9] = []Issue{*first, *second}
	api.deps[4] = []Issue{*testIssue(1, "open")} // ordinary unlabelled blocker
	ideation := testIssue(2, "open")
	ideation.Repository = "o/outcomes"
	ideation.Labels = []string{LabelIdeation}
	api.deps[5] = []Issue{*ideation}

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if len(q.all()) != 0 {
		t.Fatalf("want no dispatch — a connected issue has an open blocker, so the merge gate holds off, got %+v", q.all())
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "o/outcomes#2") {
		t.Errorf("reason %q does not name the open blocker o/outcomes#2: every connected issue is resolved, not just the first", reason)
	}
	if n := api.callCount("IssueBlocks"); n != 1 {
		t.Errorf("IssueBlocks called %d time(s), want 1", n)
	}
	if n := api.callCount("IssueDependencies:r/4"); n != 1 {
		t.Errorf("IssueDependencies on the first connected issue called %d time(s), want 1", n)
	}
	if n := api.callCount("IssueDependencies:outcomes/5"); n != 1 {
		t.Errorf("IssueDependencies on the second connected issue called %d time(s), want 1", n)
	}
	if n := api.callCount("IssueDependencies:outcomes/2"); n != 0 {
		t.Errorf("IssueDependencies on a connected issue's blocker called %d time(s), want 0: one hop per connected issue, no recursion", n)
	}
}

func TestHandler_PRSynced_DoesNotFetchConnectedIssue(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)

	serve(t, h, signedRequest(t, "s3cret", "pull_request_sync", "synchronized", prPayload("o/r", 9, "synchronized")))
	if len(q.all()) != 1 || !strings.Contains(q.all()[0].Prompt, "action="+string(ActionReview)) {
		t.Fatalf("want one review dispatch, got %+v", q.all())
	}
	if n := api.callCount("IssueBlocks"); n != 0 {
		t.Errorf("IssueBlocks called %d time(s) on PR sync, want 0: the gate hop is PR reviewed, PR commented and the sweep, not a sync", n)
	}
}

// TestHandler_PRReviewed_FetchesConnectedIssueOneHop pins the fetch
// surface of the review path: a PR-reviewed delivery performs the gate
// hop — one IssueBlocks, one IssueDependencies per connected issue, no
// recursion — so the merge gate is fed where it applies
// (§forgejo/webhook/re-fetch, §forgejo/decisions/merge-gate).
func TestHandler_PRReviewed_FetchesConnectedIssueOneHop(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	ideation := testIssue(1, "open")
	ideation.Labels = []string{LabelIdeation}
	api.deps[4] = []Issue{*ideation}

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if len(q.all()) != 0 {
		t.Fatalf("want no dispatch — the merge gate holds the approved merge off, got %+v", q.all())
	}
	if n := api.callCount("IssueBlocks"); n != 1 {
		t.Errorf("IssueBlocks called %d time(s), want 1 (one hop, no recursion)", n)
	}
	if n := api.callCount("IssueDependencies:r/4"); n != 1 {
		t.Errorf("IssueDependencies on the connected issue called %d time(s), want 1", n)
	}
	if n := api.callCount("IssueDependencies:r/1"); n != 0 {
		t.Errorf("IssueDependencies on the blocker called %d time(s), want 0: one hop, no recursion", n)
	}
}

// TestHandler_PRReviewed_ConnectedIssueFetchFailureHoldsOff pins the
// fail-closed hold-off on the review path: a failed hop read holds the
// PR open naming the failure, never defaulting into the
// review-following decisions (§forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_ConnectedIssueFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.issueBlocksErr = errors.New("blocks unavailable")

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if n := api.callCount("IssueBlocks"); n != 1 {
		t.Errorf("IssueBlocks called %d time(s), want 1: the delivery must reach the hop for this test to test it", n)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched despite failed connected-issue re-fetch: %+v", q.all())
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark recorded after failed re-fetch: %+v", w)
	}
}

// TestHandler_PRReviewed_ConnectedIssueBlocksFetchFailureHoldsOff pins
// the same fail-closed hold-off when it is the connected issue's
// *blockers* whose read fails: the merge gate never reads "no blockers"
// off a failed listing (§forgejo/webhook/re-fetch,
// §forgejo/decisions/merge-gate).
func TestHandler_PRReviewed_ConnectedIssueBlocksFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	api.issueDepsErr = errors.New("dependencies unavailable")

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if n := api.callCount("IssueDependencies"); n != 1 {
		t.Errorf("IssueDependencies called %d time(s), want 1: the delivery must reach the blocker resolution for this test to test it", n)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched despite failed blocker re-fetch: %+v", q.all())
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark recorded after failed re-fetch: %+v", w)
	}
}

// TestHandler_ReconcilePR_FetchesConnectedIssueOneHop pins the sweep
// half of the hop: the sweep's synthetic current-state event for a PR
// performs the same one hop, so the merge gate is fed before the sweep's
// review-following and synced-like branches
// (§forgejo/webhook/re-fetch, §forgejo/decisions/transition-table).
func TestHandler_ReconcilePR_FetchesConnectedIssueOneHop(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.repos = []Repository{testRepo("o/r")}
	api.pulls[9] = testPR(9, "open", true)
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: testPR(9, "open", true).HeadSHA}}
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	ideation := testIssue(1, "open")
	ideation.Labels = []string{LabelIdeation}
	api.deps[4] = []Issue{*ideation}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if len(q.all()) != 0 {
		t.Fatalf("want no dispatch — the merge gate holds the sweep's merge off, got %+v", q.all())
	}
	if n := api.callCount("IssueBlocks"); n != 1 {
		t.Errorf("IssueBlocks called %d time(s), want 1 (one hop, no recursion)", n)
	}
	if n := api.callCount("IssueDependencies:r/4"); n != 1 {
		t.Errorf("IssueDependencies on the connected issue called %d time(s), want 1", n)
	}
}

// TestHandler_PRLabelDelivery_IgnoredWithoutFetching pins that a label
// delivery stays cheaply ignored even with a connected issue blocked by
// an open ideation issue: it must not reach the decision, no re-fetch,
// no dispatch (§forgejo/webhook/event-mapping).
func TestHandler_PRLabelDelivery_IgnoredWithoutFetching(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.blocks[9] = []Issue{*testIssue(4, "open")}
	ideation := testIssue(1, "open")
	ideation.Labels = []string{LabelIdeation}
	api.deps[4] = []Issue{*ideation}

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_label", "labeled", prPayload("o/r", 9, "labeled")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
	if len(api.calls) != 0 {
		t.Errorf("client called for ignored label delivery: %v", api.calls)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched for ignored label delivery")
	}
}

func TestHandler_RefetchWins(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// The payload says opened, but the re-fetched issue is closed.
	api.issues[7] = testIssue(7, "closed")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("dispatched despite the re-fetched issue being closed")
	}
}

func TestHandler_RefetchFailure_HoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// f.err fails the object re-fetch only; the scope listing stays
	// healthy so the delivery actually reaches the re-fetch stage
	// rather than holding off at the scope test.
	api.err = errors.New("boom")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
	if n := api.callCount("GetIssue"); n != 1 {
		t.Errorf("GetIssue called %d time(s), want 1: the delivery must reach the re-fetch for this test to test it", n)
	}
	if len(q.all()) != 0 {
		t.Errorf("task dispatched despite failed re-fetch")
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark recorded after failed re-fetch: %+v", w)
	}
}

func TestHandler_WatermarkAndIdempotency(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("first delivery: status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 1 {
		t.Fatalf("got %d tasks, want 1", len(q.all()))
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// The watermark records the dispatched action's declared digest, not
	// the issue's timestamp (§forgejo/state/watermark, s-git/maitred#259).
	if want := digestFor(ActionImplement, Event{}, State{Issue: api.issues[7]}); w == nil || w.Action != string(ActionImplement) || w.Revision != want {
		t.Errorf("watermark = %+v, want implement @ the declared digest %s", w, want)
	}

	// A second identical delivery holds off.
	rec = serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("second delivery: status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 1 {
		t.Errorf("got %d tasks, want 1 (idempotent)", len(q.all()))
	}
}

// TestHandler_PRMerged_NoOwnWatermark: a merged PR dispatches nothing
// for its own object (only the cascade), so no watermark is recorded
// for the PR key.
func TestHandler_PRMerged_NoOwnWatermark(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "closed", true)
	api.pulls[9].Merged = true
	api.blocks[9] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request", "closed", prPayload("o/r", 9, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("got %d tasks, want none for the PR's own object", len(q.all()))
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none (a hold-off records nothing)", w)
	}
}

func TestHandler_TaskFields(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1", len(tasks))
	}
	task := tasks[0]
	wantPrompt := "action=implement repo=o/r kind=issue number=7 issue=https://forge.example.com/o/r/issues/7 pr= sender=alice"
	if task.Prompt != wantPrompt {
		t.Errorf("prompt = %q, want %q", task.Prompt, wantPrompt)
	}
	if task.Persona != "implementer" {
		t.Errorf("persona = %q, want the action's declared identity", task.Persona)
	}
	if task.Timeout != int((2 * time.Hour).Seconds()) {
		t.Errorf("timeout = %d, want %d", task.Timeout, int((2 * time.Hour).Seconds()))
	}
	if !strings.HasPrefix(task.ID, "forgejoeng-") {
		t.Errorf("task ID = %q, want the forgejoeng- prefix", task.ID)
	}
}

// TestHandler_TaskDedupKey: a dispatch carries the dedup key of its
// dispatch identity — the key's repo, kind, and number, the action, and
// the revision — so a queue system with de-duplication can squelch a
// re-dispatch of the same (action, revision) while the first task is
// still pending (§forgejo/webhook/the-pipeline).
func TestHandler_TaskDedupKey(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1", len(tasks))
	}
	// The dedup key carries the digest the dispatch is watermarked on,
	// so a state relation with no delivery — which moves that digest and
	// no timestamp — is a different key that dispatches freely
	// (§forgejo/webhook/the-pipeline, s-git/maitred#259).
	want := "forgejoeng-o/r-issue-7-implement-" + digestFor(ActionImplement, Event{}, State{Issue: api.issues[7]})
	if tasks[0].DedupKey != want {
		t.Errorf("dedup key = %q, want %q", tasks[0].DedupKey, want)
	}
}

// TestDispatch_DedupKeyStable: re-dispatching the same (action,
// revision) yields the same dedup key, and a different revision yields
// a different one (§forgejo/webhook/the-pipeline).
func TestDispatch_DedupKeyStable(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.issues[7] = testIssue(7, "open")
	ev := Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"}
	_, st, err := eng.refetch(ev)
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	if err := eng.dispatch(ev, st, ActionImplement); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if err := eng.dispatch(ev, st, ActionImplement); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	tasks := q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2", len(tasks))
	}
	if tasks[0].DedupKey == "" || tasks[0].DedupKey != tasks[1].DedupKey {
		t.Errorf("dedup keys = %q, %q; want equal and non-empty", tasks[0].DedupKey, tasks[1].DedupKey)
	}

	// A new revision (the issue was edited) is a different dispatch
	// identity.
	api.issues[7].UpdatedAt = testUpdatedAt.Add(time.Hour)
	_, st2, err := eng.refetch(ev)
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	if err := eng.dispatch(ev, st2, ActionImplement); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	tasks = q.all()
	if tasks[2].DedupKey == tasks[0].DedupKey {
		t.Errorf("dedup key = %q after a revision change, want a different key", tasks[2].DedupKey)
	}
}

// TestDispatch_DedupKeyPR: a PR dispatch's dedup key carries the head
// sha, so a synced PR (a new head) is a different dispatch identity
// (§forgejo/webhook/the-pipeline).
func TestDispatch_DedupKeyPR(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.pulls[9] = testPR(9, "open", true)
	ev := Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"}
	_, st, err := eng.refetch(ev)
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	if err := eng.dispatchLens(ev, st, eng.cfg.Reviews[0], revisionFor(ev, st)); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1", len(tasks))
	}
	// The key carries the lens alongside the action and the revision:
	// the fan-out's tasks are three tasks over one head, not one
	// squelched trio (§forgejo/decisions/review-lenses).
	want := "forgejoeng-o/r-pr-9-review-bob-sha-9"
	if tasks[0].DedupKey != want {
		t.Errorf("dedup key = %q, want %q", tasks[0].DedupKey, want)
	}
}

// TestDispatch_LensDedupKeysDistinct: the fan-out over a three-lens
// chain produces three distinct dedup keys — the queue squelches a
// re-dispatch of one lens, never of the chain
// (§forgejo/webhook/the-pipeline, §forgejo/decisions/review-lenses).
func TestDispatch_LensDedupKeysDistinct(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	eng.cfg.Reviews = []ReviewLens{
		{Identity: "lens-a", Prompt: "/pr-review-a {{.PRURL}}", Timeout: time.Hour},
		{Identity: "lens-b", Prompt: "/pr-review-b {{.PRURL}}", Timeout: time.Hour},
		{Identity: "lens-c", Prompt: "/pr-review-c {{.PRURL}}", Timeout: time.Hour},
	}
	api.pulls[9] = testPR(9, "open", true)
	ev := Event{Type: EventPROpened, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"}
	_, st, err := eng.refetch(ev)
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	seen := map[string]bool{}
	for _, lens := range eng.cfg.Reviews {
		if err := eng.dispatchLens(ev, st, lens, revisionFor(ev, st)); err != nil {
			t.Fatalf("dispatchLens(%s): %v", lens.Identity, err)
		}
		key := q.all()[len(q.all())-1].DedupKey
		if seen[key] {
			t.Fatalf("lens %s repeats dedup key %q", lens.Identity, key)
		}
		seen[key] = true
	}
}

// TestDispatch_DedupKeyDistinctRepos: repos that would encode
// identically under the task ID's "-" replacement (a-b/c and a/b-c)
// still produce distinct dedup keys — the key carries the repo
// verbatim (§forgejo/webhook/the-pipeline).
func TestDispatch_DedupKeyDistinctRepos(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.issues[7] = testIssue(7, "open")
	for _, repo := range []string{"a-b/c", "a/b-c"} {
		ev := Event{Type: EventIssueOpened, Repo: repo, Kind: KindIssue, Number: 7, Sender: "alice"}
		_, st, err := eng.refetch(ev)
		if err != nil {
			t.Fatalf("refetch: %v", err)
		}
		if err := eng.dispatch(ev, st, ActionImplement); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
	}
	tasks := q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2", len(tasks))
	}
	if tasks[0].DedupKey == tasks[1].DedupKey {
		t.Errorf("dedup keys = %q for both a-b/c and a/b-c, want distinct", tasks[0].DedupKey)
	}
}

// TestDispatch_TitleAndRefURL: a dispatch names its work. The title leads
// with the subject's issue or PR title and the `repo#number` reference and
// ends with the action's verb in a parenthesis; the URL is the pull
// request's when the state carries one and the issue's otherwise — empty
// where the state carries neither, since the engine invents no link. A long
// subject is not truncated: the title runs to its full length and the queue
// system's container cuts off the overflow (§forgejo/webhook/the-pipeline).
func TestDispatch_TitleAndRefURL(t *testing.T) {
	long := strings.Repeat("x", 200)

	cases := []struct {
		name   string
		prompt *PromptConfig
		ev     Event
		st     State
		action Action
		lens   bool
		want   string
		url    string
	}{
		{
			name:   "issue dispatch",
			ev:     Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{Issue: testIssue(7, "open")},
			action: ActionImplement,
			want:   "issue 7 (o/r#7) (Implement)",
			url:    "https://forge.example.com/o/r/issues/7",
		},
		{
			name:   "lens review dispatch",
			ev:     Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"},
			st:     State{PR: testPR(9, "open", true)},
			action: ActionReview,
			lens:   true,
			want:   "pr 9 (o/r#9) (Review as bob)",
			url:    "https://forge.example.com/o/r/pulls/9",
		},
		{
			// A pull request alongside its issue is named by the pull
			// request: title and URL name the same object.
			name:   "pull request dispatch with its issue",
			ev:     Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"},
			st:     State{Issue: testIssue(7, "open"), PR: testPR(9, "open", true)},
			action: ActionMergeOrWait,
			want:   "pr 9 (o/r#9) (Merge-or-wait)",
			url:    "https://forge.example.com/o/r/pulls/9",
		},
		{
			// The state carries neither object, so there is no name to lead
			// with and the title names the action and the reference alone.
			// A prompt naming no URL placeholder keeps dispatching
			// (§forgejo/config/canned-prompts).
			name:   "state with no object",
			prompt: &PromptConfig{Prompt: "/housekeeping {{.Repo}}", Identity: "sweeper", Timeout: time.Hour},
			ev:     Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{},
			action: ActionWrapUp,
			want:   "Wrap-up (o/r#7)",
		},
		{
			// A long subject still runs to its full length ahead of the
			// reference and the verb: the engine elides nothing and leaves the
			// overflow to be cut off by the queue system's container.
			name:   "long subject is not truncated",
			ev:     Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{Issue: &Issue{Number: 7, Title: long, State: "open", HTMLURL: "https://forge.example.com/o/r/issues/7"}},
			action: ActionImplement,
			want:   long + " (o/r#7) (Implement)",
			url:    "https://forge.example.com/o/r/issues/7",
		},
		{
			// A long repository name costs the composed line nothing
			// either: the subject survives in full beside the reference.
			name:   "long reference keeps the subject",
			ev:     Event{Type: EventIssueOpened, Repo: strings.Repeat("r", 200), Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{Issue: testIssue(7, "open")},
			action: ActionImplement,
			want:   "issue 7 (" + strings.Repeat("r", 200) + "#7) (Implement)",
			url:    "https://forge.example.com/o/r/issues/7",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, _, q, _ := newTestEngine(t)
			if tc.prompt != nil {
				eng.cfg.Actions[string(tc.action)] = *tc.prompt
			}
			if tc.lens {
				if err := eng.dispatchLens(tc.ev, tc.st, eng.cfg.Reviews[0], revisionFor(tc.ev, tc.st)); err != nil {
					t.Fatalf("dispatchLens: %v", err)
				}
			} else if err := eng.dispatch(tc.ev, tc.st, tc.action); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1", len(tasks))
			}
			if tasks[0].Title != tc.want {
				t.Errorf("title = %q, want %q", tasks[0].Title, tc.want)
			}
			if tasks[0].URL != tc.url {
				t.Errorf("url = %q, want %q", tasks[0].URL, tc.url)
			}
		})
	}
}

// TestDispatch_WithoutURLArgument: a canned prompt that asks for a URL the
// state cannot fill renders as a command naming no object — "/issue-
// implementer " — and Pi reports nothing over one, so the persona would
// simply start without its parameter (#121). The dispatch fails loudly
// instead and enqueues nothing (§forgejo/config/canned-prompts,
// §forgejo/webhook/the-pipeline).
func TestDispatch_WithoutURLArgument(t *testing.T) {
	issuePrompt := PromptConfig{Prompt: "/issue-implementer {{.IssueURL}}", Identity: "implementer", Timeout: time.Hour}
	prPrompt := PromptConfig{Prompt: "/pr-reviewer {{.PRURL}}", Identity: "reviewer", Timeout: time.Hour}

	cases := []struct {
		name       string
		prompt     PromptConfig
		ev         Event
		st         State
		action     Action
		wantErr    bool
		wantSuffix string
	}{
		{
			name:       "issue path with its issue",
			prompt:     issuePrompt,
			ev:         Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:         State{Issue: testIssue(7, "open")},
			action:     ActionImplement,
			wantSuffix: "https://forge.example.com/o/r/issues/7",
		},
		{
			name:   "issue path with no issue",
			prompt: issuePrompt,
			ev:     Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{},
			action: ActionImplement, wantErr: true,
		},
		{
			name:       "PR path with its pull request",
			prompt:     prPrompt,
			ev:         Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"},
			st:         State{PR: testPR(9, "open", true)},
			action:     ActionReview,
			wantSuffix: "https://forge.example.com/o/r/pulls/9",
		},
		{
			name:   "PR path with no pull request",
			prompt: prPrompt,
			ev:     Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"},
			st:     State{},
			action: ActionReview, wantErr: true,
		},
		{
			// A prompt that asks for no URL is the deployment's choice;
			// the guard only refuses prompts that ask and get nothing.
			name:   "prompt naming no URL",
			prompt: PromptConfig{Prompt: "/housekeeping {{.Repo}}", Identity: "sweeper", Timeout: time.Hour},
			ev:     Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			st:     State{},
			action: ActionImplement,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, _, q, _ := newTestEngine(t)
			eng.cfg.Actions[string(tc.action)] = tc.prompt
			err := eng.dispatch(tc.ev, tc.st, tc.action)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("dispatch succeeded, want it to refuse an invocation with no object")
				}
				if len(q.all()) != 0 {
					t.Errorf("dispatch enqueued %d task(s) despite naming no object", len(q.all()))
				}
				return
			}
			if err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1", len(tasks))
			}
			if tc.wantSuffix == "" {
				return
			}
			if !strings.HasSuffix(tasks[0].Prompt, tc.wantSuffix) {
				t.Errorf("prompt = %q, want the invocation with its URL", tasks[0].Prompt)
			}
		})
	}
}

// TestHandler_IssueClosed_Cascade: a closed issue unblocks its open
// blocks whose blockers are all closed, and the cascade dispatches
// implement for them (§forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_Cascade(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// Issue 7 (closed) blocks issue 10 (open); 10's only blocker is 7.
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (implement for issue 10)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "kind=issue number=10") {
		t.Errorf("prompt = %q, want implement for issue 10", tasks[0].Prompt)
	}
	// The cascade dispatch records the cascade key's watermark.
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionImplement) {
		t.Errorf("cascade watermark = %+v, want implement", w)
	}
}

// TestHandler_IssueClosed_CascadeWatermarkHolds: a cascade key that
// already has an implement watermark at the current revision is not
// re-dispatched.
func TestHandler_IssueClosed_CascadeWatermarkHolds(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	api.deps[10] = []Issue{*testIssue(7, "closed")}
	// The key's watermark records a landed implement at the declared digest of
	// the state both paths re-fetch — issue and blocker rows alike — with the
	// instant the re-fire bound paces on, which is what spaces an attempt at a
	// digest that has not moved (§forgejo/decisions/inputs,
	// §forgejo/decisions/loop-prevention, s-git/maitred#259).
	fired := time.Now()
	if err := store.Save(Key{Repo: "o/r", Kind: KindIssue, Number: 10},
		Watermark{
			Action:   string(ActionImplement),
			Revision: digestFor(ActionImplement, Event{}, State{Issue: api.issues[10], Blockers: api.deps[10]}),
			FiredAt:  &fired,
		}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("got %d tasks, want none (already dispatched)", len(q.all()))
	}
}

// TestCascadeHoldOffReason_QualifiesByTheKeyRepositoryRoles: a cascade
// hold-off is qualified by the roles of the repository holding its key,
// so it never promises wrap-up where those roles exclude it — and never
// names a role a failed listing merely failed to establish
// (§forgejo/webhook/repository-roles, §forgejo/decisions/unblock-cascade).
func TestCascadeHoldOffReason_QualifiesByTheKeyRepositoryRoles(t *testing.T) {
	base := "issue 2 is an open outcome tracker still blocked by other/repo#3; wrap-up held off"
	tests := []struct {
		name    string
		repo    string
		repos   []Repository
		listErr error
		want    []string
		deny    string
	}{
		{
			name:  "the key repository admits wrap-up: nothing qualifies the reason",
			repo:  "o/outcomes",
			repos: []Repository{testRepo("o/r"), testRepoOutcomes("o/outcomes")},
			deny:  "inadmissible",
		},
		{
			name:  "the key repository holds only the work-item role: the action and its role are named",
			repo:  "o/r",
			repos: []Repository{testRepo("o/r")},
			want:  []string{string(ActionWrapUp), maitredOutcomesTopic},
		},
		{
			name: "the key repository holds no role: the exclusion is named",
			repo: "o/off",
			repos: []Repository{
				testRepo("o/r"),
				{Owner: "o", Name: "off", FullName: "o/off"},
			},
			want: []string{"holds no maitred role"},
		},
		{
			name:    "a failed listing names the failure, never an exclusion",
			repo:    "o/r",
			listErr: errors.New("boom"),
			want:    []string{"scope of repo o/r could not be proven", "boom"},
			deny:    "holds no maitred role",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eng, api, _, _ := newTestEngine(t)
			api.repos = tt.repos
			api.listReposErr = tt.listErr
			got := eng.cascadeHoldOffReason(CascadeHoldOff{
				Key:    Key{Repo: tt.repo, Kind: KindIssue, Number: 2},
				Reason: base,
			})
			if !strings.HasPrefix(got, base) {
				t.Errorf("reason %q does not start from the decision's own reason", got)
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("reason %q does not name %q", got, want)
				}
			}
			if tt.deny != "" && strings.Contains(got, tt.deny) {
				t.Errorf("reason %q names %q, want it to stay silent on the roles", got, tt.deny)
			}
		})
	}
}

// TestHandler_IssueClosed_CascadeWrapUpInadmissibleHoldsOff: the cascade
// classifies an outcome tracker as wrap-up, and wrap-up is
// inadmissible in a repository holding only the work-item role: the
// hold-off names the action and the required role
// (§forgejo/webhook/repository-roles, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeWrapUpInadmissibleHoldsOff(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	tracker := testIssue(10, "open")
	tracker.Labels = append(tracker.Labels, LabelOutcome)
	api.issues[10] = tracker
	api.blocks[7] = []Issue{*tracker}
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none (wrap-up is inadmissible in a work-item repository)", len(tasks))
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if d.Dispatched {
		t.Errorf("decision log records a dispatch of %q, want a hold-off", d.Action)
	}
	for _, want := range []string{string(ActionWrapUp), maitredOutcomesTopic} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q does not name %q", d.Reason, want)
		}
	}
}

// TestHandler_PRMerged_Cascade: a merged PR's connected issue is the
// cascade root; its open blocks whose blockers are all closed are
// dispatched. The delivery's own outbound rows enter the graph through
// the same drop as every other end of a blocking edge, so a historical
// pull-request row among them roots the walk at the issue beside it and
// leaves its drop in the log (§forgejo/webhook/re-fetch,
// s-git/maitred#212).
func TestHandler_PRMerged_Cascade(t *testing.T) {
	for _, tc := range []struct {
		name   string
		blocks []Issue
		drop   bool
	}{
		{"the issue the delivery blocks", []Issue{*testIssue(7, "closed")}, false},
		{"a pull request's row beside it", func() []Issue {
			row := testIssue(11, "open")
			row.IsPull = true
			return []Issue{*row, *testIssue(7, "closed")}
		}(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, _ := newTestEngine(t)
			var log bytes.Buffer
			eng.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			h := NewHandler(eng, "s3cret", nil)
			// PR 9 (merged) blocks issue 7 (closed); 7 blocks issue 10
			// (open), whose only blocker is 7.
			api.pulls[9] = testPR(9, "closed", true)
			api.pulls[9].Merged = true
			api.blocks[9] = tc.blocks
			api.issues[7] = testIssue(7, "closed")
			api.issues[10] = testIssue(10, "open")
			api.blocks[7] = []Issue{*testIssue(10, "open")}
			api.deps[10] = []Issue{*testIssue(7, "closed")}

			rec := serve(t, h, signedRequest(t, "s3cret", "pull_request", "closed", prPayload("o/r", 9, "closed")))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 (implement for issue 10); all = %+v", len(tasks), tasks)
			}
			if !strings.Contains(tasks[0].Prompt, "kind=issue number=10") {
				t.Errorf("prompt = %q, want implement for issue 10", tasks[0].Prompt)
			}
			if got := strings.Contains(log.String(), "dropping a pull-request row"); got != tc.drop {
				t.Errorf("the log names a dropped pull-request row = %v, want %v:\n%s", got, tc.drop, log.String())
			}
		})
	}
}

// TestHandler_PRMerged_ConnectedIssueStillOpen: the cascade walks the
// connected issue's blocks; a block still blocked by the open connected
// issue is not dispatched.
func TestHandler_PRMerged_ConnectedIssueStillOpen(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "closed", true)
	api.pulls[9].Merged = true
	api.blocks[9] = []Issue{*testIssue(7, "open")}
	api.issues[7] = testIssue(7, "open")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	api.deps[10] = []Issue{*testIssue(7, "open")}

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request", "closed", prPayload("o/r", 9, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if len(q.all()) != 0 {
		t.Errorf("got %d tasks, want none (issue 10 still blocked)", len(q.all()))
	}
}

func TestHandler_CrossRepoCascade(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// Issue 7 in o/r (closed) blocks issue 10 in o/other (open); both
	// repositories are maitred-enabled, so the cascade may dispatch in
	// either (§forgejo/webhook/the-scope-cache).
	api.repos = append(api.repos, testRepo("o/other"))
	api.issues[7] = testIssue(7, "closed")
	cross := testIssue(10, "open")
	cross.Repository = "o/other"
	cross.HTMLURL = "https://forge.example.com/o/other/issues/10"
	api.issues[10] = cross
	api.blocks[7] = []Issue{*cross}
	crossBlocker := testIssue(7, "closed")
	api.deps[10] = []Issue{*crossBlocker}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "repo=o/other kind=issue number=10") {
		t.Errorf("prompt = %q, want implement for o/other issue 10", tasks[0].Prompt)
	}
}

// TestDispatch_WatermarkNamesTheLoggedRevision walks the write paths
// that record a dispatch's watermark and checks each records the
// revision the decision log names for the same dispatch. The two are
// separate derivations — the dispatched action's declared digest and
// the object's revision — and where they part the log describes a
// dispatch at a revision the store never recorded
// (§forgejo/state/watermark, §forgejo/webhook/the-pipeline,
// §forgejo/decisions/actions). A fan-out records its revisions per
// subject slot, so its line names each dispatched subject's own digest
// beside its identity: every slot digest the dispatch wrote is a value
// the reader finds in the line (§forgejo/observability/the-decision-log,
// s-git/maitred#260).
func TestDispatch_WatermarkNamesTheLoggedRevision(t *testing.T) {
	t.Run("the pipeline's issue and PR legs", func(t *testing.T) {
		cases := []struct {
			name      string
			eventType string
			action    string
			payload   map[string]any
			key       Key
			// fanOut records its revisions per subject slot rather than
			// in the watermark's main slot
			// (§forgejo/state/watermark).
			fanOut bool
			// lenses overrides the configured lens list where the case
			// needs one beside the default.
			lenses []ReviewLens
			// wantTasks is the dispatches the case lands; one unless the
			// row fans out over more than one lens.
			wantTasks int
			setup     func(api *fakeAPI)
		}{
			{
				name: "implement on an opened issue", eventType: "issues", action: "opened",
				payload: issuePayload("o/r", 7, "opened"),
				key:     Key{Repo: "o/r", Kind: KindIssue, Number: 7},
				setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			},
			{
				name: "reassess on an edited issue", eventType: "issues", action: "edited",
				payload: issuePayload("o/r", 7, "edited"),
				key:     Key{Repo: "o/r", Kind: KindIssue, Number: 7},
				setup:   func(api *fakeAPI) { api.issues[7] = testIssue(7, "open") },
			},
			{
				name: "rebase on a PR opened with conflicts", eventType: "pull_request", action: "opened",
				payload: prPayload("o/r", 9, "opened"),
				key:     Key{Repo: "o/r", Kind: KindPR, Number: 9},
				setup:   func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", false) },
			},
			{
				name: "review fan-out on an opened PR", eventType: "pull_request", action: "opened",
				payload: prPayload("o/r", 9, "opened"),
				key:     Key{Repo: "o/r", Kind: KindPR, Number: 9},
				fanOut:  true,
				// Two lenses, so the line must name two subjects' digests:
				// a single-lens case cannot tell the per-subject fold from
				// the whole-chain one.
				lenses: []ReviewLens{
					{Identity: "bob", Prompt: "/review-bob {{.PRURL}}", Timeout: 30 * time.Minute},
					{Identity: "lens-b", Prompt: "/review-lens-b {{.PRURL}}", Timeout: 30 * time.Minute},
				},
				wantTasks: 2,
				setup:     func(api *fakeAPI) { api.pulls[9] = testPR(9, "open", true) },
			},
			{
				name: "merge-or-wait on an approved opted-in PR", eventType: "pull_request_review_approved", action: "approved",
				payload: prPayload("o/r", 9, "approved"),
				key:     Key{Repo: "o/r", Kind: KindPR, Number: 9},
				setup: func(api *fakeAPI) {
					api.pulls[9] = optedInDelivery(testPR(9, "open", true), api, 4)
					api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				eng, api, q, store := newTestEngine(t)
				if tc.lenses != nil {
					eng.cfg.Reviews = tc.lenses
				}
				h := NewHandler(eng, "s3cret", nil)
				tc.setup(api)
				rec := serve(t, h, signedRequest(t, "s3cret", tc.eventType, tc.action, tc.payload))
				if rec.Code != http.StatusNoContent {
					t.Fatalf("status = %d, want 204", rec.Code)
				}
				want := tc.wantTasks
				if want == 0 {
					want = 1
				}
				if len(q.all()) != want {
					t.Fatalf("got %d tasks, want %d", len(q.all()), want)
				}
				w, err := store.Load(tc.key)
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if w == nil {
					t.Fatal("the dispatch recorded no watermark")
				}
				logged := decisionFor(t, eng, tc.key)
				if tc.fanOut {
					if len(w.Subjects) == 0 {
						t.Fatal("the fan-out recorded no subject slots")
					}
					for lens, slot := range w.Subjects {
						if !strings.Contains(logged.Revision, slot.Revision) || !strings.Contains(logged.Revision, lens) {
							t.Errorf("the %s slot records revision %q, the decision log names %q — want each dispatched subject's digest beside its identity", lens, slot.Revision, logged.Revision)
						}
					}
					return
				}
				if logged.Revision != w.Revision {
					t.Errorf("the decision log names revision %q, the watermark records %q",
						logged.Revision, w.Revision)
				}
			})
		}
	})

	t.Run("the cascade's issue leg", func(t *testing.T) {
		eng, api, q, store := newTestEngine(t)
		api.issues[10] = testIssue(10, "open")
		key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
		cd := CascadeDispatch{Key: key, Action: ActionImplement}
		if _, err := eng.dispatchCascade(cd, "alice"); err != nil {
			t.Fatalf("dispatchCascade: %v", err)
		}
		if len(q.all()) != 1 {
			t.Fatalf("got %d tasks, want 1 (implement for issue 10)", len(q.all()))
		}
		w, err := store.Load(key)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if w == nil {
			t.Fatal("the cascade recorded no watermark")
		}
		if want := digestFor(ActionImplement, Event{}, State{Issue: api.issues[10], Blockers: api.deps[10]}); w.Revision != want {
			t.Errorf("the cascade's watermark records %q, want the digest of the leg's own declared inputs, %q", w.Revision, want)
		}
	})
}

// decisionFor returns the recorded decision for one key
// (§forgejo/observability/the-decision-log).
func decisionFor(t *testing.T, eng *Engine, k Key) DecisionRecord {
	t.Helper()
	for _, tr := range eng.Tracked() {
		if tr.Key == k {
			return tr.Decision
		}
	}
	t.Fatalf("no decision recorded for %s", k.String())
	return DecisionRecord{}
}

// trackerFixtureCrossRepo returns an open outcome tracker in repo,
// blocked only by the closed issue 7 of o/r
// (§forgejo/decisions/unblock-cascade).
func trackerFixtureCrossRepo(repo string) *Issue {
	tracker := testIssue(10, "open")
	tracker.Labels = append(tracker.Labels, LabelOutcome)
	tracker.Repository = repo
	tracker.HTMLURL = "https://forge.example.com/" + repo + "/issues/10"
	return tracker
}

// TestHandler_IssueClosed_CascadeWrapUpAcrossRoleBoundary: a cascade
// rooted at an issue in a work-item repository newly unblocks an
// outcome tracker in an outcomes repository — the emission is
// wrap-up, admissible where the key lives, and the tracker key's
// watermark records wrap-up. Where the historical authoring left a
// pull request's row among the tracker's blockers the wrap-up lands
// just the same: the assembly reads that row as absent, so it holds
// nothing over the walk (§forgejo/decisions/unblock-cascade,
// §forgejo/webhook/repository-roles, §forgejo/webhook/re-fetch,
// s-git/maitred#211, s-git/maitred#212).
func TestHandler_IssueClosed_CascadeWrapUpAcrossRoleBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		deps []Issue
	}{
		{"issue blockers only", []Issue{*testIssue(7, "closed")}},
		{"a pull request's row beside the closed blocker", func() []Issue {
			row := testIssue(9, "open")
			row.IsPull = true
			return []Issue{*testIssue(7, "closed"), *row}
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, store := newTestEngine(t)
			h := NewHandler(eng, "s3cret", nil)
			api.repos = append(api.repos, testRepoOutcomes("o/outcomes"))
			api.issues[7] = testIssue(7, "closed")
			tracker := trackerFixtureCrossRepo("o/outcomes")
			api.issues[10] = tracker
			api.blocks[7] = []Issue{*tracker}
			api.deps[10] = tc.deps

			rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 (wrap-up for tracker 10)", len(tasks))
			}
			if !strings.Contains(tasks[0].Prompt, "action=wrap-up repo=o/outcomes kind=issue number=10") {
				t.Errorf("prompt = %q, want the wrap-up dispatch for o/outcomes issue 10", tasks[0].Prompt)
			}
			w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 10})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if w == nil || w.Action != string(ActionWrapUp) {
				t.Errorf("tracker watermark = %+v, want wrap-up", w)
			}
		})
	}
}

// TestHandler_IssueClosed_CascadeWrapUpWatermarkHolds: the cascade's
// wrap-up emission is guarded by the key's own watermark, keyed on the
// digest of the wrap-up declaration's inputs — a cascade does not
// re-fire wrap-up at a state it has already dispatched at
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259).
func TestHandler_IssueClosed_CascadeWrapUpWatermarkHolds(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = append(api.repos, testRepoOutcomes("o/outcomes"))
	api.issues[7] = testIssue(7, "closed")
	tracker := trackerFixtureCrossRepo("o/outcomes")
	api.issues[10] = tracker
	api.blocks[7] = []Issue{*tracker}
	api.deps[10] = []Issue{*testIssue(7, "closed")}
	fired := time.Now()
	if err := store.Save(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 10},
		Watermark{
			Action:   string(ActionWrapUp),
			Revision: digestFor(ActionWrapUp, Event{}, State{Issue: tracker, Blockers: api.deps[10]}),
			FiredAt:  &fired,
		}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (wrap-up already dispatched at the revision)", n)
	}
}

// TestHandler_IssueClosed_CascadeWrapUpWaitsForTheForestReview: the
// cascade leg that newly unblocks a tracker asks the same review
// declaration the sweep's tracker row asks, so the close the ordinary
// "last member closes" sequence would land waits behind the read the
// forest is owed; the emission's hold-off names the review, and the close
// arrives with the verdict (§forgejo/decisions/unblock-cascade,
// §forgejo/decisions/transition-table, s-git/maitred#301).
func TestHandler_IssueClosed_CascadeWrapUpWaitsForTheForestReview(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	eng.cfg.ForestReviewerIdentity = "forest-reviewer"
	h := NewHandler(eng, "s3cret", nil)
	api.repos = append(api.repos, testRepoOutcomes("o/outcomes"))
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = trackerFixtureCrossRepo("o/outcomes")
	api.blocks[7] = []Issue{*api.issues[10]}
	root := testIssue(5, "closed")
	root.Labels = []string{LabelIdeation}
	api.issues[5] = root
	api.deps[10] = []Issue{*root, *testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if n := len(tasks); n != 1 {
		t.Fatalf("got %d tasks, want the one run this forest is owed, not the close", n)
	}
	if strings.Contains(tasks[0].Prompt, "action="+string(ActionWrapUp)) {
		t.Errorf("the close landed despite the read the forest is owed: %q", tasks[0].Prompt)
	}
	// The emission handed this tracker to the sweep, so the re-check asks its
	// rows here — and the curation row asks before the owed review, the order
	// the sweep's tracker row keeps. The emission's own hold-off is the fact this
	// test is named for, and the key's row holds the later answer, so the reason
	// is read where it still lands: the structured decision log
	// (§forgejo/webhook/the-re-check, §forgejo/observability/the-decision-log,
	// §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move).
	if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)) {
		t.Errorf("prompt = %q, want the curation run the forest is owed", tasks[0].Prompt)
	}
	if !strings.Contains(log.String(), "owed a forest review") {
		t.Errorf("the log does not carry the review the forest is owed: %s", log.String())
	}
}

// TestHandler_IssueClosed_CascadeBlockedTrackerNamesBlockers: closing
// one of a tracker's blockers records a cascade hold-off naming the
// blockers that remain open, and dispatches nothing. The record carries
// the tracker's own state and revision — an unrelated close event must
// not blank the tracker's dashboard row — and names that wrap-up is
// inadmissible in a repository holding only the work-item role
// (§forgejo/decisions/unblock-cascade, §forgejo/observability/the-decision-log,
// §forgejo/webhook/repository-roles).
func TestHandler_IssueClosed_CascadeBlockedTrackerNamesBlockers(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[11] = testIssue(11, "open")
	tracker := trackerFixtureCrossRepo("o/r")
	api.issues[10] = tracker
	api.blocks[7] = []Issue{*tracker}
	api.deps[10] = []Issue{*testIssue(7, "closed"), *testIssue(11, "open")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (the tracker is still blocked)", n)
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if d.Dispatched {
		t.Fatalf("decision log records a dispatch of %q, want a hold-off", d.Action)
	}
	for _, want := range []string{LabelOutcome, "o/r#11"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q does not name %q", d.Reason, want)
		}
	}
	// The tracker's own state and revision ride the record: the hold-off
	// must not downgrade the dashboard row of an object it did not decide
	// (§forgejo/observability/the-dashboard-view).
	if d.State != "open" {
		t.Errorf("record state = %q, want open (the tracker's own state)", d.State)
	}
	if want := issueRevision(tracker); d.Revision != want {
		t.Errorf("record revision = %q, want %s (the tracker's own revision)", d.Revision, want)
	}
	// o/r holds only the work-item role, so the record must not promise a
	// wrap-up those roles exclude.
	for _, want := range []string{string(ActionWrapUp), maitredOutcomesTopic} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q does not name the inadmissible %q", d.Reason, want)
		}
	}
}

// TestHandler_IssueClosed_CascadeBlockedTrackerAdmissibleReason: the same
// hold-off for a tracker in an outcomes repository names only its open
// blockers — the roles admit wrap-up there, so nothing qualifies the
// reason (§forgejo/webhook/repository-roles, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeBlockedTrackerAdmissibleReason(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = append(api.repos, testRepoOutcomes("o/outcomes"))
	api.issues[7] = testIssue(7, "closed")
	tracker := trackerFixtureCrossRepo("o/outcomes")
	api.issues[10] = tracker
	blocker := testIssue(11, "open")
	blocker.Repository = "o/outcomes"
	api.blocks[7] = []Issue{*tracker}
	api.deps[10] = []Issue{*testIssue(7, "closed"), *blocker}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (the tracker is still blocked)", n)
	}
	d := decisionFor(t, eng, Key{Repo: "o/outcomes", Kind: KindIssue, Number: 10})
	if d.Dispatched {
		t.Fatalf("decision log records a dispatch of %q, want a hold-off", d.Action)
	}
	if !strings.Contains(d.Reason, "o/outcomes#11") {
		t.Errorf("reason %q does not name the open blocker o/outcomes#11", d.Reason)
	}
	if strings.Contains(d.Reason, "inadmissible") {
		t.Errorf("reason %q qualifies an action the roles admit", d.Reason)
	}
}

// TestHandler_ClosedTracker_CascadeEmitsNothing: closing the tracker
// roots its own cascade — its members are closed, the walk cycles
// back to the visited root, and nothing is emitted. Termination is
// tested, not assumed (§forgejo/decisions/unblock-cascade).
func TestHandler_ClosedTracker_CascadeEmitsNothing(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	tracker := trackerFixtureCrossRepo("o/r")
	tracker.State = "closed"
	api.issues[10] = tracker
	api.issues[8] = testIssue(8, "closed")
	api.blocks[10] = []Issue{*testIssue(8, "closed")}
	api.blocks[8] = []Issue{*tracker}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 10, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (a closed tracker cascades to nothing)", n)
	}
}

// TestHandler_IssueClosed_CascadeTrackerNeverGetsImplement: a
// tracker the graph mislabels (the outcome label arrived after the
// graph walk) still never receives implement — the re-fetched state
// wins and the reserved-label insurance holds the emission off
// (§forgejo/decisions/transition-table, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeTrackerNeverGetsImplement(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	tracker := trackerFixtureCrossRepo("o/r")
	api.issues[10] = tracker
	// The graph node carries no labels: the walk classifies it as
	// implement; the re-fetch says otherwise.
	api.blocks[7] = []Issue{{Number: 10, State: "open", Repository: "o/r"}}
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (implement is never dispatched for a tracker)", n)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none (nothing was dispatched)", w)
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if !strings.Contains(d.Reason, LabelOutcome) {
		t.Errorf("reason %q does not name the %s label", d.Reason, LabelOutcome)
	}
}

// TestHandler_IssueClosed_CascadeWrapUpLabelGoneHoldsOff: a wrap-up
// emission whose re-fetched issue no longer carries the outcome label
// holds off saying so — the state wins over the graph data, and the
// sweep decides the issue afresh (§forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeWrapUpLabelGoneHoldsOff(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	h := NewHandler(eng, "s3cret", nil)
	api.repos = append(api.repos, testRepoOutcomes("o/outcomes"))
	api.issues[7] = testIssue(7, "closed")
	tracker := trackerFixtureCrossRepo("o/outcomes")
	api.blocks[7] = []Issue{*tracker}
	// The label was removed before the dispatch: the re-fetch reads a
	// plain issue.
	plain := testIssue(10, "open")
	plain.Repository = "o/outcomes"
	api.issues[10] = plain
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (the state no longer calls for wrap-up)", n)
	}
	d := decisionFor(t, eng, Key{Repo: "o/outcomes", Kind: KindIssue, Number: 10})
	if d.Dispatched {
		t.Errorf("the row dispatched %q over an issue that is no longer a tracker", d.Action)
	}
	// The emission's hold-off named the label that went — the state winning over
	// the graph data, which is this test's subject; the re-check reached the same
	// object afterwards and its row is the one the key holds, so the label's
	// reason is read where it still lands: the structured decision log
	// (§forgejo/webhook/the-re-check, §forgejo/observability/the-decision-log).
	if !strings.Contains(log.String(), "no longer carries the "+LabelOutcome+" label") {
		t.Errorf("reason does not state that the outcome label is gone: %s", log.String())
	}
	if !strings.Contains(d.Reason, "re-check readied by") {
		t.Errorf("reason %q does not say the close's re-check reached this object", d.Reason)
	}
}

// TestHandler_IssueOpened_DeliveryInFlight_HoldsOff: an opened issue an
// open pull request auto-closes is not an implement candidate — the
// delivery is found through the auto-close relation, with no blocking row
// naming a pull request anywhere in its blocker list. The reason names the
// delivery, so a reader of the decision log sees the work the hold-off is
// waiting on (§forgejo/decisions/actions, §forgejo/webhook/re-fetch,
// s-git/maitred#211).
func TestHandler_IssueOpened_DeliveryInFlight_HoldsOff(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	delivery := testPR(9, "open", true)
	closesIssues(delivery, "#7")
	api.openPulls["r"] = []PullRequest{*delivery}
	api.pulls[delivery.Number] = delivery

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (delivery already in flight)", n)
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if !strings.Contains(d.Reason, "o/r#9") {
		t.Errorf("reason %q does not name the delivery o/r#9", d.Reason)
	}
}

// TestHandler_Reconcile_DeliveryInFlight_HoldsOff: the sweep's row for an
// open issue holds `implement` off while a pull request auto-closing it
// stands open. With the blocking row unread the sweep is the leg that
// re-fires `implement` at an unmoved digest, so this is the read that
// keeps a second delivery from being started — one per swept issue, the
// row's own (§forgejo/reconciliation/the-sweep, §forgejo/decisions/actions,
// s-git/maitred#211).
func TestHandler_Reconcile_DeliveryInFlight_HoldsOff(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.issues[7] = testIssue(7, "open")
	delivery := testPR(9, "open", true)
	closesIssues(delivery, "#7")
	api.openPulls["r"] = []PullRequest{*delivery}
	api.pulls[delivery.Number] = delivery

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "maitred"})

	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (delivery already in flight)", n)
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if !strings.Contains(d.Reason, "o/r#9") {
		t.Errorf("reason %q does not name the delivery o/r#9", d.Reason)
	}
}

// TestRefetch_IssueBlockers_DropsPullRequestRows: a dependency row that
// resolves to a pull request is read as absent. It stands in neither the
// blocker list nor the connected pull requests, and the decision log names
// the reference it dropped at debug level (§forgejo/webhook/re-fetch,
// s-git/maitred#211).
func TestRefetch_IssueBlockers_DropsPullRequestRows(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	api.issues[7] = testIssue(7, "open")
	closed := testIssue(8, "closed")
	row := testIssue(9, "open")
	row.IsPull = true
	api.deps[7] = []Issue{*closed, *row}

	_, st, err := eng.refetch(Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	if len(st.Blockers) != 1 || st.Blockers[0].Number != 8 {
		t.Errorf("blockers = %+v, want only closed issue 8", st.Blockers)
	}
	if len(st.ConnectedPRs) != 0 {
		t.Errorf("connected PRs = %+v, want none: a row is no delivery", st.ConnectedPRs)
	}
	if !strings.Contains(log.String(), "o/r#9") {
		t.Errorf("log does not name the dropped reference o/r#9:\n%s", log.String())
	}
}

// TestDispatchCascade_IssueLeg_HoldsOffForDelivery: the closure that
// removed an issue's last blocker does not dispatch implement while a pull
// request auto-closing it stands open — the row's hold-off reads the
// delivery relation, not the graph (§forgejo/decisions/unblock-cascade,
// s-git/maitred#211).
func TestDispatchCascade_IssueLeg_HoldsOffForDelivery(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	api.issues[10] = testIssue(10, "open")
	blocker := testIssue(3, "closed")
	blocker.Repository = "o/other"
	api.deps[10] = []Issue{*blocker}
	delivery := testPR(11, "open", true)
	closesIssues(delivery, "o/r#10")
	api.openPulls["r"] = []PullRequest{*delivery}
	api.pulls[delivery.Number] = delivery

	key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
	if _, err := eng.dispatchCascade(CascadeDispatch{Key: key, Action: ActionImplement}, "alice"); err != nil {
		t.Fatalf("dispatchCascade: %v", err)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (delivery in flight)", n)
	}
	d := decisionFor(t, eng, key)
	if !strings.Contains(d.Reason, "o/r#11") {
		t.Errorf("reason %q does not name the delivery o/r#11", d.Reason)
	}
}

// TestDispatchCascade_RefusesAKeyOfAnotherKind: the dispatcher is the
// cascade's point of power, so a key naming no issue fails there rather
// than being read through the issue surface — the forge represents a
// pull request as an issue, so the read would answer with an object no
// caller named and dispatch, and watermark, against it
// (§forgejo/decisions/unblock-cascade, §forgejo/client/operations,
// s-git/maitred#212).
func TestDispatchCascade_RefusesAKeyOfAnotherKind(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	// The number the wrong-kind key names does resolve to something on
	// the issue surface, so a dispatcher that asked the question would
	// find an issue to act on.
	api.issues[9] = testIssue(9, "open")

	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}
	if _, err := eng.dispatchCascade(CascadeDispatch{Key: key, Action: ActionImplement}, "alice"); !errors.Is(err, errCascadeKeyKind) {
		t.Errorf("dispatchCascade = %v, want the wrong-kind refusal", err)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none; all = %+v", len(tasks), tasks)
	}
	w, err := store.Load(key)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want the refused key to leave the store as it found it", w)
	}
}

// TestHandler_Cascade_Transitive: the cascade walks through closed
// blockers — closing 7 (which blocks 8, already closed, which blocks
// 9) unblocks 9.
func TestHandler_Cascade_Transitive(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[8] = testIssue(8, "closed")
	api.issues[9] = testIssue(9, "open")
	api.blocks[7] = []Issue{*testIssue(8, "closed")}
	api.blocks[8] = []Issue{*testIssue(9, "open")}
	api.deps[9] = []Issue{*testIssue(8, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "number=9") {
		t.Errorf("prompt = %q, want implement for issue 9", tasks[0].Prompt)
	}
}

// TestHandler_Cascade_Cycle: a cycle in the blocker graph terminates
// (visited set) and dispatches nothing.
func TestHandler_Cascade_Cycle(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[8] = testIssue(8, "closed")
	api.blocks[7] = []Issue{*testIssue(8, "closed")}
	api.blocks[8] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (cycle)", n)
	}
}

// TestHandler_Cascade_DropsPullRequestRows: a pull request's row among a
// closed issue's blocks is read as absent, so the walk emits no key for
// it: the close wakes nothing, no watermark of the pull request's number
// is written, and the log names the reference it dropped
// (§forgejo/webhook/re-fetch, §forgejo/decisions/unblock-cascade,
// s-git/maitred#212).
func TestHandler_Cascade_DropsPullRequestRows(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	row := testIssue(9, "open")
	row.IsPull = true
	api.blocks[7] = []Issue{*row}
	api.issues[9] = row
	api.pulls[9] = testPR(9, "open", true)

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Fatalf("got %d tasks, want none: a delivery is no node in the graph; all = %+v", n, q.all())
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 9})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: the walk emitted no issue key for the row", w)
	}
	if !strings.Contains(log.String(), "dropping a pull-request row") || !strings.Contains(log.String(), "o/r#9") {
		t.Errorf("log does not name the dropped reference o/r#9:\n%s", log.String())
	}
}

// TestGraphNode_ReadBudgetStopsTheWalk: the cascade walk's reads are
// bounded per event, and a graph deep enough to exceed the bound stops
// the walk at the bound instead of reading on. A chain of closed
// issues longer than maxCascadeWalkReads is a walk that cannot
// complete, and a partial graph is never handed back as a cascade: the
// walk fails with the budget error, having made no read beyond the
// bound (§forgejo/decisions/unblock-cascade, s-git/maitred#246).
func TestGraphNode_ReadBudgetStopsTheWalk(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	for i := 1; i <= maxCascadeWalkReads; i++ {
		api.blocks[i] = []Issue{*testIssue(i+1, "closed")}
	}
	_, err := eng.graphNode(testIssue(1, "closed"))
	if !errors.Is(err, errCascadeWalkBudget) {
		t.Fatalf("graphNode error = %v, want the walk-budget error", err)
	}
	if n := api.callCount("IssueBlocks:"); n != maxCascadeWalkReads {
		t.Errorf("%d graph read(s), want the walk to stop at its budget of %d", n, maxCascadeWalkReads)
	}
}

// TestGraphNode_ReadBudgetChargesDependencyReads: the budget prices
// every read the walk makes, not just the blocks listing — each open
// row's dependency read is charged too. A closed root fanning out to
// more open issues than the budget pays for stops with exactly
// maxCascadeWalkReads reads spent, whichever side of the fan-out they
// fell on (§forgejo/decisions/unblock-cascade).
func TestGraphNode_ReadBudgetChargesDependencyReads(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	var open []Issue
	for i := 2; i <= maxCascadeWalkReads+2; i++ {
		open = append(open, *testIssue(i, "open"))
		api.deps[i] = []Issue{*testIssue(1, "closed")}
	}
	api.blocks[1] = open
	_, err := eng.graphNode(testIssue(1, "closed"))
	if !errors.Is(err, errCascadeWalkBudget) {
		t.Fatalf("graphNode error = %v, want the walk-budget error", err)
	}
	if n := api.callCount("IssueBlocks:") + api.callCount("IssueDependencies:"); n != maxCascadeWalkReads {
		t.Errorf("%d graph read(s), want the walk to stop at its budget of %d", n, maxCascadeWalkReads)
	}
}

// TestGraphNode_ReadBudgetChargesIssuesNotEdges: the budget prices the
// issues a walk reaches, not the edges between them — an open issue that
// several closed parents list is asked for its blockers once, the way
// the visited set stops the walk from re-walking a closed node. Multi-
// blocker issues are the shape the cascade exists to read, so a fan-in
// forest whose edges outnumber the bound is an honest graph: it completes
// under the bound instead of losing its cascade to a hold-off
// (§forgejo/decisions/unblock-cascade, s-git/maitred#246).
func TestGraphNode_ReadBudgetChargesIssuesNotEdges(t *testing.T) {
	const fanIn = 24
	eng, api, _, _ := newTestEngine(t)
	var closed []Issue
	for n := 2; n <= 1+fanIn; n++ {
		closed = append(closed, *testIssue(n, "closed"))
	}
	var open []Issue
	for n := 2 + fanIn; n < 5+fanIn; n++ {
		open = append(open, *testIssue(n, "open"))
		api.deps[n] = []Issue{*testIssue(2, "closed")}
	}
	api.blocks[1] = closed
	for n := 2; n <= 1+fanIn; n++ {
		api.blocks[n] = open
	}

	node, err := eng.graphNode(testIssue(1, "closed"))
	if err != nil {
		t.Fatalf("graphNode error = %v, want a fan-in forest to complete under the bound", err)
	}
	if n := api.callCount("IssueDependencies:"); n != len(open) {
		t.Errorf("%d dependency read(s), want one per open issue (%d), not one per edge", n, len(open))
	}
	if n := api.callCount("IssueBlocks:") + api.callCount("IssueDependencies:"); n > maxCascadeWalkReads {
		t.Errorf("%d graph read(s), want at most the budget of %d", n, maxCascadeWalkReads)
	}
	// Every repeated row still carries its blockers: the walk reuses the
	// answer it already has rather than leaving the row a leaf.
	for _, parent := range node.Blocks {
		for _, block := range parent.Blocks {
			if len(block.Blockers) != 1 {
				t.Fatalf("open row %d carries %d blocker(s), want the reused answer", block.Issue.Number, len(block.Blockers))
			}
		}
	}
}

// TestHandler_IssueClosed_CascadeWalkBudgetHoldsOff: an event whose
// cascade walk reaches the bound resolves the way an incomplete graph
// read resolves today — a hold-off naming the failure, which the next
// sweep backstops. The close dispatches nothing computed from the rows
// the walk happened to collect and records no decision; the logged
// re-fetch failure carries the budget as its reason
// (§forgejo/webhook/re-fetch, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeWalkBudgetHoldsOff(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	for i := 7; i < 7+maxCascadeWalkReads; i++ {
		api.blocks[i] = []Issue{*testIssue(i+1, "closed")}
	}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want none (a walk that hit its bound never yields a cascade)", n)
	}
	if n := api.callCount("IssueBlocks:"); n != maxCascadeWalkReads {
		t.Errorf("%d graph read(s), want the walk to stop at its budget of %d", n, maxCascadeWalkReads)
	}
	if got := eng.Tracked(); len(got) != 1 || got[0].Decision.Dispatched {
		t.Errorf("Tracked() = %v, want the hold-off a graph read that could not be paid for leaves", got)
	} else if reason := got[0].Decision.Reason; !strings.Contains(reason, "the re-fetched state could not be proven") {
		t.Errorf("hold-off reason = %q, want it to state the re-fetch whose graph walk went unread", reason)
	}
}

// TestHandler_Cascade_MissingIssue: a blocked issue that no longer
// exists in the API is skipped (the re-fetch error is logged).
func TestHandler_Cascade_MissingIssue(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.blocks[7] = []Issue{*testIssue(8, "open")} // 8 is absent from the API

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (missing issue)", n)
	}
}

// TestHandler_Cascade_ClosedInMeantime: a block that is closed by the
// time the cascade re-fetches it is not dispatched.
func TestHandler_Cascade_ClosedInMeantime(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[8] = testIssue(8, "closed") // the graph says open, the re-fetch says closed
	api.blocks[7] = []Issue{*testIssue(8, "open")}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 0 {
		t.Errorf("got %d tasks, want 0 (closed in the meantime)", n)
	}
}

// TestHandler_CorruptWatermark_Continues: a corrupt on-disk watermark
// is treated as lost (logged, continued without) and re-saved after a
// successful dispatch (§forgejo/state/lossiness).
func TestHandler_CorruptWatermark_Continues(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	key := Key{Repo: "o/r", Kind: KindIssue, Number: 7}
	if err := os.WriteFile(filepath.Join(store.dir, key.fileName()), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt watermark: %v", err)
	}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if n := len(q.all()); n != 1 {
		t.Fatalf("got %d tasks, want 1", n)
	}
	w, err := store.Load(key)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionImplement) {
		t.Errorf("watermark = %+v, want implement re-saved", w)
	}
}

// TestNewEngine_DefaultLogger: a nil logger falls back to the default.
func TestNewEngine_DefaultLogger(t *testing.T) {
	eng := NewEngine(&fakeAPI{}, nil, testConfig(), nil, nil)
	if eng == nil || eng.log == nil {
		t.Fatal("NewEngine: want engine with default logger")
	}
}

func TestSplitRepo(t *testing.T) {
	if o, n := splitRepo("noslash"); o != "noslash" || n != "" {
		t.Errorf("splitRepo(noslash) = (%q, %q), want (noslash, \"\")", o, n)
	}
	if o, n := splitRepo("o/r"); o != "o" || n != "r" {
		t.Errorf("splitRepo(o/r) = (%q, %q), want (o, r)", o, n)
	}
}

func TestHandler_QueueFailure_HoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	q.err = errors.New("queue down")

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark recorded despite failed dispatch: %+v", w)
	}
}

// TestHandler_Concurrent_SameKey: concurrent deliveries for the same key
// are serialised on the watermark store's per-key lock, so an
// idempotent event dispatches exactly once.
func TestHandler_Concurrent_SameKey(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")

	const n = 10
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
		}()
	}
	wg.Wait()

	if got := len(q.all()); got != 1 {
		t.Errorf("got %d tasks, want 1 (serialised on the key lock)", got)
	}
}

// TestHandler_Concurrent_DifferentKeys: events for different keys
// proceed in parallel.
func TestHandler_Concurrent_DifferentKeys(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "open")
	api.issues[8] = testIssue(8, "open")

	var wg sync.WaitGroup
	for _, n := range []int{7, 8} {
		wg.Add(1)
		go func(number int) {
			defer wg.Done()
			serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", number, "opened")))
		}(n)
	}
	wg.Wait()

	if got := len(q.all()); got != 2 {
		t.Errorf("got %d tasks, want 2", got)
	}
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"action":"opened"}`)
	valid := sign("s3cret", body)

	if !verifySignature([]byte("s3cret"), body, valid) {
		t.Error("valid signature rejected")
	}
	if verifySignature([]byte("wrong"), body, valid) {
		t.Error("wrong secret accepted")
	}
	if verifySignature([]byte("s3cret"), body, "") {
		t.Error("empty signature accepted")
	}
	if verifySignature(nil, body, valid) {
		t.Error("nil secret accepted")
	}
	if verifySignature([]byte("s3cret"), body, "not-hex") {
		t.Error("non-hex signature accepted")
	}
}

func TestMapEvent(t *testing.T) {
	cases := []struct {
		eventType string
		action    string
		payload   map[string]any
		want      Event
		ok        bool
	}{
		{
			"issues", "opened", issuePayload("o/r", 7, "opened"),
			Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"issues", "edited", issuePayload("o/r", 7, "edited"),
			Event{Type: EventIssueEdited, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"issues", "closed", issuePayload("o/r", 7, "closed"),
			Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"issue_label", "label_updated", issuePayload("o/r", 7, "label_updated"),
			Event{Type: EventIssueLabelsChanged, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"issue_label", "label_cleared", issuePayload("o/r", 7, "label_cleared"),
			Event{Type: EventIssueLabelsChanged, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"issue_comment", "created", issuePayload("o/r", 7, "created"),
			Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"},
			true,
		},
		{
			"pull_request", "opened", prPayload("o/r", 9, "opened"),
			Event{Type: EventPROpened, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request", "closed", prPayload("o/r", 9, "closed"),
			Event{Type: EventPRClosed, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request_sync", "synchronized", prPayload("o/r", 9, "synchronized"),
			Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request_review_approved", "approved", prPayload("o/r", 9, "approved"),
			Event{Type: EventPRReviewed, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request_review_rejected", "rejected", prPayload("o/r", 9, "rejected"),
			Event{Type: EventPRReviewed, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request_review_comment", "created", prPayload("o/r", 9, "created"),
			Event{Type: EventPRReviewed, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{
			"pull_request_comment", "created", prPayload("o/r", 9, "created"),
			Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"},
			true,
		},
		{"push", "", map[string]any{}, Event{}, false},
		{"issues", "reopened", issuePayload("o/r", 7, "reopened"), Event{}, false},
		{"pull_request", "edited", prPayload("o/r", 9, "edited"), Event{}, false},
		{"unknown", "", map[string]any{}, Event{}, false},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/%s", tc.eventType, tc.action), func(t *testing.T) {
			ev, ok := mapEvent(tc.eventType, wireEventFromPayload(t, tc.payload))
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v (event %+v)", ok, tc.ok, ev)
			}
			if tc.ok && ev != tc.want {
				t.Errorf("event = %+v, want %+v", ev, tc.want)
			}
		})
	}
}

func wireEventFromPayload(t *testing.T, payload map[string]any) wireEvent {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var p wireEvent
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return p
}

// TestDispatchCascade_ReservedLabelHeldOff: a newly unblocked issue
// carrying a reserved label (here human-task) is never an implement
// dispatch — the cascade hold-off names the label and is recorded in
// the decision log for the cascade key
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/transition-table).
func TestDispatchCascade_ReservedLabelHeldOff(t *testing.T) {
	var log bytes.Buffer
	api := newFakeAPI()
	api.repos = []Repository{testRepo("o/r")}
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, nil)))
	closed := &Issue{Number: 7, State: "closed", UpdatedAt: testUpdatedAt, Repository: "o/r"}
	api.issues[7] = closed
	unblocked := &Issue{Number: 8, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/r", Labels: []string{LabelHumanTask}}
	api.issues[8] = unblocked
	api.blocks[7] = []Issue{*unblocked}
	api.deps[8] = []Issue{*closed}

	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d cascade tasks for a human-ticketed issue, want none", len(tasks))
	}
	var rec map[string]any
	for _, e := range parseLogLines(t, log.Bytes()) {
		if e["msg"] == "decision" && e["key"] == "o/r/issue/8" {
			rec = e
		}
	}
	if rec == nil {
		t.Fatalf("cascade key has no decision-log entry, want its hold-off recorded")
	}
	reason, _ := rec["reason"].(string)
	if !strings.Contains(reason, "human-task") || !strings.Contains(reason, "never an implement candidate") {
		t.Errorf("cascade hold-off reason = %q, want it to name the label and the denial", reason)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 8})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
}

// --- The merge gate (§forgejo/decisions/merge-gate) -------------------------------------------

// mergeGateFixtures wires PR 9 (open, mergeable, approved at head) whose
// connected issue 7 it blocks; issue 7 is blocked by open issue 3 and
// by PR 9 itself (the delivery record). It returns the pieces a merge
// gate test needs.
func mergeGateFixtures(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	api := newFakeAPI()
	api.repos = []Repository{testRepo("o/r")}
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, nil)))
	api.pulls[9] = testPR(9, "open", true)
	// The body names the issue the blocking edge already connects:
	// the merge opt-in is that delivered issue's label, read through
	// the body's closing reference
	// (§forgejo/decisions/merge-gate, s-git/maitred#228).
	api.pulls[9].Body = "Delivers issue 7.\n\nFixes #7"
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.blocks[9] = []Issue{*testIssue(7, "open")}
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[7] = []Issue{*testIssue(3, "open"), *prSelf}
	return eng, api, q, store, &log
}

func reasonFor(t *testing.T, log *bytes.Buffer, key string) string {
	t.Helper()
	reasons := decisionReasons(t, log, key)
	if len(reasons) == 0 {
		return ""
	}
	return reasons[0]
}

// lastReasonFor returns the newest decision recorded for key — what a
// test reads when it feeds one object twice and the first decision is
// the dispatch the second one is bounded by.
func lastReasonFor(t *testing.T, log *bytes.Buffer, key string) string {
	t.Helper()
	reasons := decisionReasons(t, log, key)
	if len(reasons) == 0 {
		return ""
	}
	return reasons[len(reasons)-1]
}

// decisionReasons returns the reason of every decision the log holds
// for key, oldest first.
func decisionReasons(t *testing.T, log *bytes.Buffer, key string) []string {
	t.Helper()
	var reasons []string
	for _, e := range parseLogLines(t, log.Bytes()) {
		if e["msg"] == "decision" && e["key"] == key {
			reason, _ := e["reason"].(string)
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// TestHandler_PRReviewed_ConnectedIssueBlockerHoldsOffMerge: an
// approved, mergeable PR whose connected issue has an open blocker
// dispatches no merge-or-wait on the review-event path; the hold-off
// names the open blockers and no watermark is recorded
// (§forgejo/decisions/merge-gate).
func TestHandler_PRReviewed_ConnectedIssueBlockerHoldsOffMerge(t *testing.T) {
	eng, api, q, store, log := mergeGateFixtures(t)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none (connected issue blocked); first = %+v", len(tasks), tasks)
	}
	reason := reasonFor(t, log, "o/r/pr/9")
	if !strings.Contains(reason, "o/r#3") {
		t.Errorf("decision-log reason %q does not name the open blocker o/r#3", reason)
	}
	if n := api.callCount("IssueBlocks:r/9"); n != 1 {
		t.Errorf("IssueBlocks on the PR = %d, want 1", n)
	}
	if n := api.callCount("IssueDependencies:r/7"); n != 1 {
		t.Errorf("IssueDependencies on the connected issue = %d, want 1", n)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
}

// TestHandler_PRReviewed_ConnectedIssueSelfEntryMerges: a pull
// request's own row among the connected issue's blockers is read as
// absent, so the gate never sees it and needs no exception of its own —
// with every issue-side blocker closed the approved PR dispatches
// merge-or-wait (§forgejo/decisions/merge-gate, §forgejo/webhook/re-fetch,
// s-git/maitred#211, s-git/maitred#212).
func TestHandler_PRReviewed_ConnectedIssueSelfEntryMerges(t *testing.T) {
	eng, api, q, store, _ := mergeGateFixtures(t)
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[7] = []Issue{*testIssue(3, "closed"), *prSelf}
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (merge-or-wait despite the self entry)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=merge-or-wait") {
		t.Errorf("prompt = %q, want merge-or-wait", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w == nil || w.Action != string(ActionMergeOrWait) || !slotIsDigest(w.Revision) {
		t.Errorf("watermark = %+v, want merge-or-wait recorded at the digest of the inputs the merge row declares", w)
	}
}

// TestHandler_PRReviewed_MergeGateFetchFailureHoldsOff: a failed
// dependency read on the merge path is a hold-off — never a silent
// "no blockers" (§forgejo/webhook/re-fetch, §forgejo/decisions/merge-gate).
func TestHandler_PRReviewed_MergeGateFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store, _ := mergeGateFixtures(t)
	api.depsErr = errors.New("dependency listing failed")
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none (failed gate read holds off)", len(tasks))
	}
	w, _ := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
}

// TestHandler_PRReviewed_ConnectedIssueInAnotherRepo: the gate's hop
// reads the dependency rows in the connected issue's own repository,
// never the event's (§forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_ConnectedIssueInAnotherRepo(t *testing.T) {
	eng, api, q, _, log := mergeGateFixtures(t)
	api.repos = append(api.repos, testRepo("o/other")) // admitted, so the row is read there
	cross := testIssue(7, "open")
	cross.Repository = "o/other"
	api.blocks[9] = []Issue{*cross}

	rec := serve(t, NewHandler(eng, "s3cret", nil),
		signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none (connected issue blocked)", len(tasks))
	}
	if n := api.callCount("IssueDependencies:other/7"); n != 1 {
		t.Errorf("IssueDependencies on the cross-repo connected issue = %d, want 1 (read in its own repo)", n)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "o/r#3") {
		t.Errorf("reason %q does not name the open blocker", reason)
	}
}

// TestHandler_PRReviewed_EdgeOutOfRemitGrantsNeitherPermissionNorHoldOff:
// a merge decision takes nothing — neither a hold-off nor a permission —
// from an issue in a repository no maitred role names, whichever of the
// two ways gathered it. The blocking edge stands on an open issue that
// would hold the merge off were the repository in the remit; the engine
// reads it nowhere and the gate decides as though it were absent
// (§forgejo/webhook/repository-roles, §forgejo/decisions/merge-gate,
// s-git/maitred#298).
func TestHandler_PRReviewed_EdgeOutOfRemitGrantsNeitherPermissionNorHoldOff(t *testing.T) {
	eng, api, q, _, log := mergeGateFixtures(t)
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[7] = []Issue{*testIssue(3, "closed"), *prSelf}
	edge := testIssue(12, "open")
	edge.Repository = "o/elsewhere"                // no maitred role names this repository
	api.deps[12] = []Issue{*testIssue(14, "open")} // an open blocker, were the row read at all
	api.blocks[9] = []Issue{*testIssue(7, "open"), *edge}
	h := NewHandler(eng, "s3cret", nil)

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	tasks := q.all()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action=merge-or-wait") {
		t.Fatalf("got %+v, want one merge-or-wait — the out-of-remit row holds nothing off", tasks)
	}
	if n := api.callCount("IssueDependencies:elsewhere/12"); n != 0 {
		t.Errorf("IssueDependencies on the out-of-remit row = %d, want 0 (read nowhere)", n)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); strings.Contains(reason, "o/elsewhere") {
		t.Errorf("decision-log reason %q names a repository outside the remit", reason)
	}
}

// TestHandler_PRReviewed_EdgeOutOfRemitGrantsNoOptIn: an issue in a
// repository outside the remit is no connected issue at all, so a
// blocking edge into one neither opts the merge in on its own label nor
// appears among the connected issues a hold-off names
// (§forgejo/decisions/merge-gate, s-git/maitred#298).
func TestHandler_PRReviewed_EdgeOutOfRemitGrantsNoOptIn(t *testing.T) {
	eng, api, q, _, log := mergeGateFixtures(t)
	delivered := testIssue(7, "open")
	delivered.Labels = nil // the delivered issue is not opted into merging
	api.issues[7] = delivered
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[7] = []Issue{*testIssue(3, "closed"), *prSelf} // nothing but the opt-in stands between this PR and the merge
	edge := testIssue(12, "open")
	edge.Repository = "o/elsewhere" // opted in, in a repository no role names
	api.blocks[9] = []Issue{*delivered, *edge}
	h := NewHandler(eng, "s3cret", nil)

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %+v, want none — an out-of-remit issue opts nothing in", tasks)
	}
	if n := api.callCount("IssueDependencies:elsewhere/12"); n != 0 {
		t.Errorf("IssueDependencies on the out-of-remit row = %d, want 0 (read nowhere)", n)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "no issue its body closes carries") {
		t.Fatalf("reason %q does not name the missing opt-in", reason)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); strings.Contains(reason, "o/elsewhere") {
		t.Errorf("reason %q lists a repository outside the remit among the connected issues", reason)
	}
}

// TestHandler_PRSynced_DoesNotFetchConnectedIssues: the push path
// dispatches no merge, so it grows no gate read
// (§forgejo/webhook/re-fetch). The open path reads no graph either, for
// the same reason — it dispatches no merge — and is pinned by
// TestHandler_PROpened_DoesNotFetchConnectedIssues
// (§forgejo/decisions/merge-gate, s-git/maitred#151).
func TestHandler_PRSynced_DoesNotFetchConnectedIssues(t *testing.T) {
	eng, api, q, _, _ := mergeGateFixtures(t)
	// The push moved the head past the approval: the fan-out re-fires
	// the lens whose approval the push invalidated
	// (§forgejo/decisions/review-lenses).
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-before-the-push"}}
	serve(t, NewHandler(eng, "s3cret", nil),
		signedRequest(t, "s3cret", "pull_request_sync", "synchronized", prPayload("o/r", 9, "synchronized")))
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (lens review re-fire)", len(tasks))
	}
	if n := api.callCount("IssueBlocks"); n != 0 {
		t.Errorf("IssueBlocks calls = %d, want 0 (no gate read on the push path)", n)
	}
}

// TestHandler_ReconcilePR_ConnectedIssueBlockerHoldsOffMerge: the sweep
// path holds off the merge at an approved head when a connected issue
// has an open blocker (§forgejo/decisions/merge-gate).
func TestHandler_ReconcilePR_ConnectedIssueBlockerHoldsOffMerge(t *testing.T) {
	eng, api, q, store, log := mergeGateFixtures(t)

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none (sweep gate holds off); first = %+v", len(tasks), tasks)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "o/r#3") {
		t.Errorf("decision-log reason %q does not name the open blocker o/r#3", reason)
	}
	w, _ := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
	if n := api.callCount("IssueBlocks:r/9"); n != 1 {
		t.Errorf("IssueBlocks on the PR = %d, want 1 (the sweep reads the gate too)", n)
	}
}

// --- The unblock cascade hands a closure's unblock to the issue (§forgejo/decisions/unblock-cascade) ---

// cascadeDeliveryFixtures: closing issue 7 unblocks issue 10, which an
// open pull request delivers. The pull request's row among issue 10's
// blockers stays in the fixture as the historical authoring the engine
// reads as absent; the delivery is found in the listing of open pull
// requests, through the auto-close reference in its body
// (§forgejo/decisions/unblock-cascade, §forgejo/webhook/re-fetch,
// s-git/maitred#211).
func cascadeDeliveryFixtures(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	api := newFakeAPI()
	api.repos = []Repository{testRepo("o/r")}
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, nil)))
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[10] = []Issue{*testIssue(7, "closed"), *prSelf}
	api.pulls[9] = testPR(9, "open", true)
	// The body names issue 10, so the delivery relation is what connects
	// the two — no blocking edge does (§forgejo/decisions/merge-gate,
	// s-git/maitred#228).
	api.pulls[9].Body = "Delivers issue 10.\n\nFixes #10"
	api.openPulls["r"] = []PullRequest{*api.pulls[9]}
	return eng, api, q, store, &log
}

// TestHandler_IssueClosed_DeliveredIssueUnblockedHoldsOff: the closure
// that removed an issue's last blocker does not dispatch implement
// while the pull request delivering it stands open — a delivery is no
// blocker, so no row of the graph says so and the leg asks the delivery
// relation instead (§forgejo/decisions/unblock-cascade,
// s-git/maitred#211). The cascade dispatches no merge of its own: a
// delivery is no node in the graph, so the merge is the sweep's row,
// the backstop the specification already names
// (§forgejo/reconciliation/the-sweep, s-git/maitred#212).
func TestHandler_IssueClosed_DeliveredIssueUnblockedHoldsOff(t *testing.T) {
	eng, _, q, store, log := cascadeDeliveryFixtures(t)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none (the delivery is in flight); all = %+v", len(tasks), tasks)
	}
	if reason := reasonFor(t, log, "o/r/issue/10"); !strings.Contains(reason, "o/r#9") {
		t.Errorf("hold-off reason %q does not name the delivery o/r#9", reason)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a held-off dispatch records nothing", w)
	}
}

// TestHandler_PRCommented_MergeReFireBoundedPerInterval: the state-governed
// merge row re-fires on a PR comment whatever the watermark records,
// but the re-fire bound keeps one unchanged head to one dispatch per
// reconcile interval — a comment supplies the event, not the clock —
// and the bounded second delivery records a hold-off naming the bound
// rather than a second task (§forgejo/decisions/loop-prevention,
// §forgejo/observability/the-decision-log).
func TestHandler_PRCommented_MergeReFireBoundedPerInterval(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, _ := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}

	for i := 0; i < 2; i++ {
		eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})
	}

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the second re-fire is bounded); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=merge-or-wait repo=o/r kind=pr number=9") {
		t.Errorf("prompt = %q, want merge-or-wait for o/r PR 9", tasks[0].Prompt)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); !strings.Contains(reason, "reconcile interval") {
		t.Errorf("decision reason %q does not name the re-fire bound", reason)
	}
}

// TestHandler_PRCommented_MergeReFireAllowedAfterInterval: the bound is
// one reconcile interval, not a permanent hold-off — with the interval
// spent, the same comment at the same head re-fires again, which is how
// a merge run that died recovers without waiting on the sweep
// (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_PRCommented_MergeReFireAllowedAfterInterval(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}

	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks after the first comment, want 1", len(tasks))
	}
	// The interval the bound waits out is spent.
	stampAtState(t, eng, Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9},
		ActionMergeOrWait, "", time.Now().Add(-eng.cfg.ReconcileInterval-time.Minute))

	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})

	if tasks := q.all(); len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 (the bound has expired); all = %+v", len(tasks), tasks)
	}
}

// TestHandler_PRCommented_MergeReFireBoundsWithoutTheWatermark: the
// bound is the stamp, not the watermark, so a store that cannot be read
// narrows the re-fire rather than switching the bound off — two comments
// at one frozen head still leave one merge task while the engine logs
// the failed read (§forgejo/decisions/loop-prevention,
// §forgejo/state/watermark).
func TestHandler_PRCommented_MergeReFireBoundsWithoutTheWatermark(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, store := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	for i := 0; i < 2; i++ {
		// The watermark cannot be read, as under a store fault: the
		// event path logs the failure and proceeds with none.
		if err := os.WriteFile(filepath.Join(store.dir, key.fileName()), []byte("{not json"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})
	}

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the bound holds without the watermark); all = %+v", len(tasks), tasks)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); !strings.Contains(reason, "reconcile interval") {
		t.Errorf("decision reason %q does not name the re-fire bound", reason)
	}
}

// TestHandler_PRCommented_MergeReFireIgnoresAStampAtAnotherRevision:
// the bound is keyed on the revision, so a stamp taken at a head the PR
// no longer holds bounds nothing — the re-fire at the current head goes
// through rather than waiting the interval out, which is the fixed point
// #197 was filed against (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_PRCommented_MergeReFireIgnoresAStampAtAnotherRevision(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})
	// A stamp taken at a state the pull request no longer stands in —
	// the digest names the head among its facts, so a moved head is a
	// different digest and bounds nothing.
	eng.stampReFireAt(key, ActionMergeOrWait, "", "digest-of-an-earlier-state", time.Now())
	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})

	tasks := q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 (a stamp at another revision bounds nothing); all = %+v", len(tasks), tasks)
	}
}

// TestHandler_PRCommented_LandedRebaseDoesNotBoundTheMergeAtItsHead: the
// bound paces one `(action, revision)`, so the rebase a sweep landed at a
// conflicted head starts no interval for the merge row — once that same
// head stands mergeable and approved, merge-or-wait is a first dispatch
// and goes out inside the interval the rebase stamped, and the decision
// log states no re-fire that did not happen
// (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_PRCommented_LandedRebaseDoesNotBoundTheMergeAtItsHead(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, _ := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	pr := optedInDelivery(testPR(9, "open", false), api, 4)
	api.pulls[9] = pr

	// The sweep finds the PR conflicted and lands a rebase at the head;
	// the head is the revision that stamp records.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks after the sweep, want 1 (the rebase); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=rebase") {
		t.Fatalf("prompt = %q, want the rebase the sweep landed", tasks[0].Prompt)
	}

	// The same head is now mergeable and stands approved: a first
	// merge-or-wait at it is not a re-fire of anything.
	api.pulls[9].Mergeable = true
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})

	tasks = q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 (another action's stamp bounds no first merge); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[1].Prompt, "action=merge-or-wait") {
		t.Errorf("prompt = %q, want merge-or-wait for o/r PR 9", tasks[1].Prompt)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); strings.Contains(reason, "re-fired") {
		t.Errorf("decision reason %q states a re-fire that never happened", reason)
	}
}

// TestHandler_PRCommented_InterleavedRebaseKeepsTheMergeBound: the bound
// keeps one stamp per key and action, so a rebase landed at a head the
// merge row already dispatched at erases none of that row's pacing —
// when that head turns mergeable again inside the interval the merge
// stamped, merge-or-wait is a re-fire the bound holds rather than a
// second dispatch (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_PRCommented_InterleavedRebaseKeepsTheMergeBound(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, _ := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	api.pulls[9] = optedInDelivery(testPR(9, "open", true), api, 4)
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}

	// A first merge-or-wait lands at the head, starting the interval the
	// merge row is paced by.
	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the first merge-or-wait); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=merge-or-wait") {
		t.Fatalf("prompt = %q, want merge-or-wait for o/r PR 9", tasks[0].Prompt)
	}

	// The base moves under an unchanged head: the sweep finds the PR
	// conflicted and lands a rebase at that same head.
	api.pulls[9].Mergeable = false
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	tasks = q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks after the sweep, want 2 (the rebase); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[1].Prompt, "action=rebase") {
		t.Fatalf("prompt = %q, want the rebase the sweep landed", tasks[1].Prompt)
	}

	// The head stands mergeable and approved again inside the interval
	// the merge stamped: its own stamp bounds the re-fire, whatever the
	// rebase stamped alongside it.
	api.pulls[9].Mergeable = true
	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "dave"})

	tasks = q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 (one action's landing must not knock another's bound out); all = %+v", len(tasks), tasks)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); !strings.Contains(reason, "reconcile interval") {
		t.Errorf("decision reason %q does not name the re-fire bound", reason)
	}
}

// TestHandler_PRCommented_MergeReFireNeverHoldsOffAnUnstampedRevision:
// the bound is a rate, never a hold-off on a revision the engine has
// not dispatched at — a watermark that records the dispatch while no
// stamp does, as after a restart, still dispatches
// (§forgejo/decisions/loop-prevention, s-git/maitred#197).
func TestHandler_PRCommented_MergeReFireNeverHoldsOffAnUnstampedRevision(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	if err := store.Save(Key{Repo: "o/r", Kind: KindPR, Number: 9},
		Watermark{Action: string(ActionMergeOrWait), Revision: "sha-9"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	eng.HandleEvent(Event{Type: EventPRCommented, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "carol"})

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the first dispatch at a revision is never bounded); all = %+v", len(tasks), tasks)
	}
}

// TestHandler_Reconcile_MergeReFireBoundedPerInterval: the sweep pays
// the bound like every other path, so two sweeps at one frozen head
// leave one merge task and one hold-off naming the bound — the interval
// is the clock, not the order the paths arrived in
// (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_Reconcile_MergeReFireBoundedPerInterval(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, _ := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	pr := optedInDelivery(testPR(9, "open", true), api, 4)
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}

	for i := 0; i < 2; i++ {
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	}

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the second sweep is bounded); all = %+v", len(tasks), tasks)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); !strings.Contains(reason, "reconcile interval") {
		t.Errorf("decision reason %q does not name the re-fire bound", reason)
	}
}

// TestHandler_IssueOpened_DecomposerAuthoredImplements: an open,
// unblocked issue authored by the decomposer, carrying no
// forest-seeding label and no connected PR, is an implement candidate
// on the opened path like any other work item: authorship is no gate —
// the seeding label is (s-git/maitred#135,
// §forgejo/decisions/transition-table).
func TestHandler_IssueOpened_DecomposerAuthoredImplements(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	member := testIssue(7, "open")
	member.Author = "decomposer"
	api.issues[7] = member

	rec := serve(t, NewHandler(eng, "s3cret", nil), signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks for an unblocked decomposer-authored member, want 1 (implement)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=implement") {
		t.Errorf("prompt = %q, want the implement action", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w == nil {
		t.Errorf("watermark = nil, want the dispatched implement revision")
	}
}

// TestHandler_IssueOpened_ForestSeedingHoldsOff: the companion of the
// gate — a newborn member the decomposer authored, still carrying
// forest-seeding, holds off while its blocking edges are being wired:
// the re-fetch sees no blockers yet, and the label — not the author —
// keeps implement from dispatching vacuously
// (§forgejo/decisions/transition-table, s-git/maitred#125).
func TestHandler_IssueOpened_ForestSeedingHoldsOff(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, store := newEngineWithLogger(t, slog.New(slog.NewJSONHandler(&log, nil)))
	member := testIssue(7, "open")
	member.Author = "decomposer"
	member.Labels = []string{LabelForestSeeding}
	api.issues[7] = member

	rec := serve(t, NewHandler(eng, "s3cret", nil), signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks for a forest-seeding member, want none", len(tasks))
	}
	entry := findEntry(t, parseLogLines(t, log.Bytes()), "decision")
	reason, _ := entry["reason"].(string)
	if !strings.Contains(reason, "forest-seeding") {
		t.Errorf("hold-off reason = %q, want it to name the seeding window", reason)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
}

// TestHandler_IssueOpened_OtherAuthorImplements: an issue authored by
// anyone else, with no blockers and no connected PR, is an implement
// candidate as before; authorship is not read at all
// (§forgejo/decisions/transition-table, s-git/maitred#135).
func TestHandler_IssueOpened_OtherAuthorImplements(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	member := testIssue(7, "open")
	member.Author = "alice"
	api.issues[7] = member

	rec := serve(t, NewHandler(eng, "s3cret", nil), signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (implement for issue 7)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=implement") {
		t.Errorf("prompt = %q, want the implement action", tasks[0].Prompt)
	}
}

// TestHandler_IssueClosed_CascadeUnblocksDecomposerAuthoredMember: the
// cascade is un-narrowed, not widened — the ideation
// ticket closing dispatches implement for the member the decomposer
// authored (§forgejo/decisions/transition-table,
// §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeUnblocksDecomposerAuthoredMember(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	// Issue 7 (the ideation ticket, closed) blocks issue 10 (the member,
	// authored by the decomposer); 10's only blocker is 7.
	api.issues[7] = testIssue(7, "closed")
	member := testIssue(10, "open")
	member.Author = "decomposer"
	api.issues[10] = member
	api.blocks[7] = []Issue{*member}
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	rec := serve(t, NewHandler(eng, "s3cret", nil), signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (implement for issue 10 from the cascade)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "kind=issue number=10") {
		t.Errorf("prompt = %q, want implement for issue 10", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionImplement) {
		t.Errorf("cascade watermark = %+v, want implement", w)
	}
}

// newOutcomesEngine builds an engine whose org holds one
// outcomes-role repository, o/out, alongside the usual work-item o/r
// (§forgejo/webhook/repository-roles).
func newOutcomesEngine(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store) {
	t.Helper()
	eng, api, q, store := newTestEngine(t)
	api.repos = []Repository{testRepo("o/r"), testRepoOutcomes("o/out")}
	return eng, api, q, store
}

// TestHandler_IdeationEventPath_DispatchesDecompose: opening, editing,
// or changing the labels of an open ideation issue in a repository with
// the outcomes role dispatches decompose and records the watermark; a
// comment authored by anyone other than the configured decomposer
// identity dispatches decompose the same way
// (§forgejo/decisions/transition-table, s-git/maitred#147).
func TestHandler_IdeationEventPath_DispatchesDecompose(t *testing.T) {
	for _, typ := range []EventType{EventIssueOpened, EventIssueEdited, EventIssueLabelsChanged, EventIssueCommented} {
		t.Run(string(typ), func(t *testing.T) {
			eng, api, q, store := newOutcomesEngine(t)
			issue := &Issue{Number: 7, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/out", Labels: []string{LabelIdeation}}
			api.issues[7] = issue

			eng.HandleEvent(Event{Type: typ, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "alice"})

			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 decompose dispatch", len(tasks))
			}
			if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)) {
				t.Errorf("prompt = %q, want the decompose action", tasks[0].Prompt)
			}
			w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
			if err != nil {
				t.Fatalf("load watermark: %v", err)
			}
			if w == nil || w.Action != string(ActionDecompose) {
				t.Errorf("watermark = %+v, want decompose at the current revision", w)
			}
		})
	}
}

// TestHandler_IdeationComment_HoldsOff: a comment created on an open
// root by the configured decomposer identity is inert: no dispatch, no
// watermark, and the reason names the authorship — the author-scoped
// guard that keeps the decomposer's own clarifying question from
// re-triggering it (§forgejo/decisions/loop-prevention,
// s-git/maitred#147).
func TestHandler_IdeationComment_HoldsOff(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, store := newOutcomesEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	issue := &Issue{Number: 7, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/out", Labels: []string{LabelIdeation}}
	api.issues[7] = issue

	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "decomposer"})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks for the decomposer's own comment on a root, want none", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
	reason, _ := findEntry(t, parseLogLines(t, log.Bytes()), "decision")["reason"].(string)
	if !strings.Contains(reason, "decomposer") {
		t.Errorf("decision-log reason = %q, want it to name the decomposer identity as the comment's author", reason)
	}
}

// TestHandler_IdeationInWorkItemRepo_DecomposeInadmissible: an open
// ideation issue in a repository holding only the work-item role is
// admitted and re-fetched, but decompose is inadmissible there: no
// dispatch, no watermark, and the hold-off names the action and the
// required role (§forgejo/webhook/repository-roles).
func TestHandler_IdeationInWorkItemRepo_DecomposeInadmissible(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, store := newTestEngine(t)
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	issue := &Issue{Number: 7, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/r", Labels: []string{LabelIdeation}}
	api.issues[7] = issue

	eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks in a work-item-only repository, want none", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none", w)
	}
	reason, _ := findEntry(t, parseLogLines(t, log.Bytes()), "decision")["reason"].(string)
	if !strings.Contains(reason, "decompose is inadmissible") || !strings.Contains(reason, "maitred-outcomes-repo") {
		t.Errorf("hold-off reason = %q, want it to name the action and the required role's topic", reason)
	}
}

// TestHandler_Decompose_NoPrompt_HoldsOffWithoutWatermark: with no
// canned prompt configured for decompose the action cannot fire, and
// the failure says so: nothing is enqueued and no watermark is recorded,
// so the sweep retries (§forgejo/config/canned-prompts,
// §forgejo/webhook/the-pipeline).
func TestHandler_Decompose_NoPrompt_HoldsOffWithoutWatermark(t *testing.T) {
	eng, api, q, store := newOutcomesEngine(t)
	cfg := testConfig()
	delete(cfg.Actions, string(ActionDecompose))
	eng.cfg = cfg
	issue := &Issue{Number: 7, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/out", Labels: []string{LabelIdeation}}
	api.issues[7] = issue

	eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "alice"})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks with no decompose prompt configured, want none", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a dispatch that cannot fire must not mark itself done", w)
	}
}

// --- Sync set: landing a group of changes together (#99) ---

// syncSetFixtures wires a minimal landing set into the fake API:
// member 4 (o/r, agentic-sync-merge) delivered by PR 9, member 5
// closed, grouped by sync issue 11 in the outcomes repository
// o/outcomes (§forgejo/decisions/sync-set).
func syncSetFixtures(api *fakeAPI) {
	member := testIssue(4, "open")
	member.Labels = append(member.Labels, LabelAgenticSyncMerge)
	closedMember := testIssue(5, "closed")
	syncIssue := testIssue(11, "open")
	syncIssue.Labels = append(syncIssue.Labels, LabelSync)
	syncIssue.Repository = "o/outcomes"
	pr := testPR(9, "open", true)
	// The delivery names the member it auto-closes: the predicate
	// resolves it from the pull-request side, not through a blocking
	// edge (§forgejo/decisions/sync-set, s-git/maitred#171).
	pr.Body = "The delivery for member 4.\n\nFixes #4"
	prAsIssue := testIssue(9, "open")
	prAsIssue.IsPull = true
	api.issues[4] = member
	api.issues[5] = closedMember
	api.issues[11] = syncIssue
	api.pulls[9] = pr
	api.openPulls["r"] = []PullRequest{*pr}
	api.reviews[9] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: pr.HeadSHA, SubmittedAt: testUpdatedAt}}
	api.blocks[9] = []Issue{*member}
	api.blocks[4] = []Issue{*syncIssue}
	api.deps[4] = []Issue{*prAsIssue}
	api.deps[5] = nil
	api.deps[11] = []Issue{*member, *closedMember}
}

func syncOutcomesRepos() []Repository {
	return []Repository{testRepo("o/r"), testRepoOutcomes("o/outcomes")}
}

// TestHandler_PRReviewed_SyncMemberHoldsOffAndDispatchesTheSet: the
// final approval in a set never merges the member PR; it dispatches
// sync against the grouping issue without waiting for a sweep, and a
// second delivery at an unchanged set state is suppressed by the
// watermark (§forgejo/decisions/sync-set).
func TestHandler_PRReviewed_SyncMemberHoldsOffAndDispatchesTheSet(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)

	req := signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved"))
	rec := serve(t, h, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (sync for 11; the member PR must not merge)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	prKey := Key{Repo: "o/r", Kind: KindPR, Number: 9}
	w, err := store.Load(prKey)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("PR watermark = %+v, want none: the approval held off", w)
	}
	syncKey := Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11}
	w, err = store.Load(syncKey)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) || w.Revision == "" {
		t.Fatalf("sync watermark = %+v, want sync at the set's declared digest", w)
	}

	// The same approval delivered again: the set state is unchanged,
	// the watermark suppresses the second dispatch.
	serve(t, h, req)
	if tasks := q.all(); len(tasks) != 1 {
		t.Errorf("got %d tasks after the repeat delivery, want 1 (watermark suppression)", len(tasks))
	}
}

// TestHandler_PRReviewed_SyncSetNotReadyStaysSilent: a set with any
// member not ready dispatches nothing and comments nowhere — an
// unlabelled open member stalls the set (§forgejo/decisions/sync-set).
func TestHandler_PRReviewed_SyncSetNotReadyStaysSilent(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	stray := testIssue(5, "open")
	stray.Labels = nil // an unlabelled member is a member awaiting a human
	api.issues[5] = stray
	member := api.issues[4]
	api.deps[11] = []Issue{*member, *stray}

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none: an unready set dispatches nothing", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("sync watermark = %+v, want none: nothing was dispatched", w)
	}
}

// autoCloseSetFixtures wires the shape s-git/maitred#180 reports: the
// member delivers through the pull request whose body auto-closes it and
// **no blocking edge** connects the member and its delivery — the edge
// §decisions/sync-set retired on the member side (s-git/maitred#171).
// The pull request therefore blocks nothing, so the approval path finds
// the landing set through the reference the body carries, exactly as the
// predicate does, rather than through an edge no implementer records
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch).
func autoCloseSetFixtures(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store, *bytes.Buffer) {
	t.Helper()
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, nil)))
	api.repos = syncOutcomesRepos()

	member := testIssue(4, "open")
	member.Labels = []string{LabelAgenticSyncMerge} // opted into the set, never into merging alone
	closedMember := testIssue(5, "closed")
	syncIssue := testIssue(11, "open")
	syncIssue.Labels = []string{LabelSync}
	syncIssue.Repository = "o/outcomes"
	pr := testPR(9, "open", true)
	pr.Body = "Deliver member 4.\n\nCloses #4"
	api.issues[4] = member
	api.issues[5] = closedMember
	api.issues[11] = syncIssue
	api.pulls[9] = pr
	api.openPulls["r"] = []PullRequest{*pr}
	api.reviews[9] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: pr.HeadSHA, SubmittedAt: testUpdatedAt}}
	api.blocks[4] = []Issue{*syncIssue} // the member's membership edge
	api.deps[11] = []Issue{*member, *closedMember}
	return eng, api, q, store, &log
}

// TestHandler_PRReviewed_AutoCloseReferenceFindsTheSet: the reported
// shape, end to end and with no sweep in sight. An open member carrying
// agentic-sync-merge blocks an open sync issue whose other member is
// closed, and the delivery is an open pull request whose body reads
// Closes #N — the member records no blocking edge, so the old read saw
// nothing and the approval merged the delivery on its own. The approval
// now holds merge-or-wait off and enqueues sync against the grouping
// issue at the set's declared digest (§forgejo/decisions/sync-set,
// §forgejo/webhook/re-fetch, s-git/maitred#180).
func TestHandler_PRReviewed_AutoCloseReferenceFindsTheSet(t *testing.T) {
	eng, _, q, store, log := autoCloseSetFixtures(t)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the one sync dispatch for 11 (the member PR must not merge): %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	if strings.Contains(tasks[0].Prompt, string(ActionMergeOrWait)) {
		t.Errorf("prompt = %q, want no merge-or-wait: the set's decision lands its delivery", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("PR watermark = %+v, want none: the approval held off", w)
	}
	w, err = store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) || w.Revision == "" {
		t.Fatalf("sync watermark = %+v, want sync at the set's declared digest", w)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "sync set") {
		t.Errorf("approval hold-off %q does not name the landing set it is waiting for", reason)
	}
}

// TestHandler_PRReviewed_AutoCloseReferenceUnreadySetDispatchesNothing:
// the mirror case. The same delivery, the same reference, and one member
// of the set standing unapproved: nothing dispatches, the queue stays
// empty and the PR stays unmerged — the hold-off fires on membership,
// and the set's own re-fetch is what decides it is not ready
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_AutoCloseReferenceUnreadySetDispatchesNothing(t *testing.T) {
	eng, api, q, store, log := autoCloseSetFixtures(t)
	stray := testIssue(12, "open")
	stray.Labels = []string{LabelAgenticSyncMerge}
	strayPR := testPR(13, "open", true)
	strayPR.Body = "Deliver member 12.\n\nFixes #12"
	api.issues[12] = stray
	api.pulls[13] = strayPR
	api.openPulls["r"] = append(api.openPulls["r"], *strayPR)
	api.reviews[13] = []Review{{Event: ReviewComment, Author: "carol", CommitID: strayPR.HeadSHA, SubmittedAt: testUpdatedAt}}
	api.deps[11] = append(api.deps[11], *stray)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none: an unready set dispatches nothing and merges nothing: %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("PR watermark = %+v, want none: the approval held off", w)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "sync set") {
		t.Errorf("approval hold-off %q does not name the landing set it is waiting for", reason)
	}
}

// TestHandler_PRReviewed_AutoCloseReferenceBlockerHoldsOffMerge: the
// union decides the merge gate too. A pull request whose body closes an
// issue with an open blocker is held off by name even though it blocks
// nothing on the graph — one relation for the delivery, read the same
// way by both the gate and the set hold-off
// (§forgejo/decisions/merge-gate, §forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_AutoCloseReferenceBlockerHoldsOffMerge(t *testing.T) {
	eng, api, q, store, log := mergeGateFixtures(t)
	api.blocks[9] = nil // the PR blocks nothing: only the body connects it
	api.issues[7] = testIssue(7, "open")
	api.pulls[9].Body = "Delivers issue 7.\n\nCloses #7"
	h := NewHandler(eng, "s3cret", nil)

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: the issue the body closes has an open blocker: %+v", len(tasks), tasks)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "o/r#3") {
		t.Errorf("reason %q does not name the open blocker o/r#3 of the issue the body closes", reason)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: the merge gate held off", w)
	}
}

// TestHandler_PRReviewed_AutoCloseReferenceFetchFailureHoldsOff: the
// extra read fails closed like every other hop — a body whose reference
// cannot be resolved is a re-fetch failure named in the log, never
// "nothing connected" and never the path's default
// (§forgejo/webhook/re-fetch).
func TestHandler_PRReviewed_AutoCloseReferenceFetchFailureHoldsOff(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)
	api.pulls[9].Body = "Delivers issue 4.\n\nFixes #4"
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.getIssueErr = errors.New("issue unavailable")

	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if n := api.callCount("GetIssue"); n != 1 {
		t.Errorf("GetIssue called %d time(s), want 1: the delivery must reach the reference read for this test to test it", n)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("task dispatched despite failed reference read: %+v", tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark recorded after failed re-fetch: %+v", w)
	}
}

// TestConnectedIssuesUnionsTheTwoRelations pins the read itself: the
// issues the body auto-closes and the issues the blocking edges name are
// one list, each carrying its blockers, deduplicated when an issue is
// reachable both ways; a reference naming a pull request is not a
// connected issue, a dangling reference is skipped as the forge skips
// it, and a body carrying no reference costs no read at all
// (§forgejo/webhook/re-fetch, §forgejo/decisions/sync-set).
func TestConnectedIssuesUnionsTheTwoRelations(t *testing.T) {
	blocked := testIssue(7, "open")
	member := testIssue(4, "open")
	member.Labels = []string{LabelAgenticSyncMerge}
	outcomesIssue := testIssue(11, "open")
	outcomesIssue.Repository = "o/outcomes"
	prAsIssue := testIssue(9, "open")
	prAsIssue.IsPull = true
	edgeOutOfRemit := testIssue(12, "open")
	edgeOutOfRemit.Repository = "o/elsewhere"
	edgeAdmitted := outcomesIssue

	cases := []struct {
		name      string
		blocks    []Issue
		body      string
		repos     []Repository
		want      []Key
		wantGet   int
		wantCalls []string
	}{
		{
			name:    "blocking edge alone",
			blocks:  []Issue{*blocked},
			body:    "No references here, not even #4.",
			want:    []Key{{Repo: "o/r", Kind: KindIssue, Number: 7}},
			wantGet: 0,
		},
		{
			name:    "auto-close reference alone",
			body:    "Delivers the member.\n\nCloses #4",
			want:    []Key{{Repo: "o/r", Kind: KindIssue, Number: 4}},
			wantGet: 1,
		},
		{
			name:   "both relations, one row each",
			blocks: []Issue{*blocked},
			body:   "Delivers the member and issue 7 too.\n\nFixes #4\nFixes #7",
			want: []Key{
				{Repo: "o/r", Kind: KindIssue, Number: 7},
				{Repo: "o/r", Kind: KindIssue, Number: 4},
			},
			wantGet: 1,
		},
		{
			name:    "an issue reachable both ways is read once",
			blocks:  []Issue{*member},
			body:    "Delivers the member.\n\nFixes #4\nAnd again, fixes #4.",
			want:    []Key{{Repo: "o/r", Kind: KindIssue, Number: 4}},
			wantGet: 0,
		},
		{
			name:   "references on consecutive lines, no shared row",
			blocks: nil,
			body:   "Delivers both.\n\nCloses #4\nCloses #7",
			want: []Key{
				{Repo: "o/r", Kind: KindIssue, Number: 4},
				{Repo: "o/r", Kind: KindIssue, Number: 7},
			},
			wantGet: 2,
		},
		{
			name:    "cross-repository reference",
			body:    "Also lands o/outcomes#11.\n\nCloses o/outcomes#11",
			repos:   syncOutcomesRepos(),
			want:    []Key{{Repo: "o/outcomes", Kind: KindIssue, Number: 11}},
			wantGet: 1,
			// Pin the resolved target, not the fixture: the read must be
			// aimed at the repository the reference resolved to
			// (§forgejo/webhook/re-fetch, s-git/maitred#185).
			wantCalls: []string{"GetIssue:outcomes/11", "IssueDependencies:outcomes/11"},
		},
		{
			// The grammar matches repository names case-insensitively and
			// so must the remit test: a mixed-case spelling of a repository
			// inside the remit resolves like its canonical casing, not a
			// silent out-of-remit skip (s-git/maitred#185 review 1304).
			name:      "a cross-repository reference in a different casing",
			body:      "Also lands O/Outcomes#11.\n\nCloses O/Outcomes#11",
			repos:     syncOutcomesRepos(),
			want:      []Key{{Repo: "o/outcomes", Kind: KindIssue, Number: 11}},
			wantGet:   1,
			wantCalls: []string{"GetIssue:outcomes/11", "IssueDependencies:outcomes/11"},
		},
		{
			name:    "a reference into a repository outside the remit reads nothing",
			body:    "Probe.\n\nCloses o/elsewhere#5",
			want:    nil,
			wantGet: 0,
		},
		{
			// The blocking-edge leg pays the remit test the reference leg
			// pays: a row in a repository no maitred role names connects
			// nothing and is read nowhere, so no merge decision follows from
			// a repository the engine was never told to work in
			// (§forgejo/webhook/repository-roles, §forgejo/decisions/merge-gate,
			// s-git/maitred#298).
			name:    "a blocking edge into a repository outside the remit reads nothing",
			blocks:  []Issue{*edgeOutOfRemit},
			body:    "No references here.",
			want:    nil,
			wantGet: 0,
		},
		{
			name:    "a blocking edge into a repository inside the remit reads there",
			blocks:  []Issue{*edgeAdmitted},
			body:    "No references here.",
			repos:   syncOutcomesRepos(),
			want:    []Key{{Repo: "o/outcomes", Kind: KindIssue, Number: 11}},
			wantGet: 0,
			wantCalls: []string{
				"IssueDependencies:outcomes/11",
			},
		},
		{
			// One issue reached both ways is one object whatever the ways
			// agree on: the gathering does not depend on which relation
			// found it (§forgejo/decisions/merge-gate).
			name:      "an admitted edge and its reference read one issue once",
			blocks:    []Issue{*edgeAdmitted},
			body:      "Delivers the outcomes issue.\n\nFixes o/outcomes#11",
			repos:     syncOutcomesRepos(),
			want:      []Key{{Repo: "o/outcomes", Kind: KindIssue, Number: 11}},
			wantGet:   0,
			wantCalls: []string{"IssueDependencies:outcomes/11"},
		},
		{
			name:    "a reference naming a path segment resolves nowhere",
			body:    "Probe.\n\nCloses ../x#5",
			want:    nil,
			wantGet: 0,
		},
		{
			name:    "a reference to a pull request is not a connected issue",
			body:    "Follows the shape of #8.\n\nFixes #9.",
			want:    nil,
			wantGet: 1,
		},
		{
			name:   "a dangling reference is skipped, the rest of the body still reads",
			blocks: []Issue{*blocked},
			body:   "Delivers the member and issue 7.\n\nFixes #4 and Fixes #99.",
			want: []Key{
				{Repo: "o/r", Kind: KindIssue, Number: 7},
				{Repo: "o/r", Kind: KindIssue, Number: 4},
			},
			wantGet: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, _, _ := newTestEngine(t)
			api.issues[4] = member
			api.issues[7] = blocked
			api.issues[9] = prAsIssue
			api.issues[11] = outcomesIssue
			api.issues[12] = edgeOutOfRemit
			api.deps[4] = []Issue{*testIssue(3, "open")}
			api.deps[7] = []Issue{*testIssue(6, "closed")}
			api.deps[11] = []Issue{*testIssue(13, "closed")}
			api.deps[12] = []Issue{*testIssue(14, "open")}
			api.blocks[9] = tc.blocks
			if tc.repos != nil {
				api.repos = tc.repos
			}

			got, err := eng.connectedIssues("o", "r", 9, tc.body, nil)
			if err != nil {
				t.Fatalf("connectedIssues: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d connected issues, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i].Issue.Repository != tc.want[i].Repo || got[i].Issue.Number != tc.want[i].Number {
					t.Errorf("row %d = %s#%d, want %s#%d", i, got[i].Issue.Repository, got[i].Issue.Number, tc.want[i].Repo, tc.want[i].Number)
				}
			}
			if n := api.callCount("GetIssue"); n != tc.wantGet {
				t.Errorf("GetIssue called %d time(s), want %d", n, tc.wantGet)
			}
			for _, prefix := range tc.wantCalls {
				if n := api.callCount(prefix); n != 1 {
					t.Errorf("%s called %d time(s), want 1", prefix, n)
				}
			}
			// One hop per connected issue, no recursion — the referenced
			// issue's blockers are read, its blockers' blockers are not.
			if n := api.callCount("IssueDependencies:r/3"); n != 0 {
				t.Errorf("IssueDependencies on a blocker called %d time(s), want 0", n)
			}
		})
	}
}

// TestConnectedIssuesReferencedIssueReadFailure: a referenced issue whose
// read — the issue itself or its blockers — fails fails the whole read,
// so the caller holds off naming the failure rather than deciding on an
// empty graph (§forgejo/webhook/re-fetch).
func TestConnectedIssuesReferencedIssueReadFailure(t *testing.T) {
	t.Run("issue read", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		api.getIssueErr = errors.New("issue unavailable")
		if _, err := eng.connectedIssues("o", "r", 9, "Fixes #4", nil); err == nil {
			t.Error("connectedIssues succeeded, want the failed issue read reported")
		}
	})
	t.Run("blockers read", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		api.issues[4] = testIssue(4, "open")
		api.issueDepsErr = errors.New("dependencies unavailable")
		if _, err := eng.connectedIssues("o", "r", 9, "Fixes #4", nil); err == nil {
			t.Error("connectedIssues succeeded, want the failed blockers read reported")
		}
	})
	t.Run("not found is not a failed read", func(t *testing.T) {
		// A 404 is the forge's definitive "no such issue" answer, which
		// the forge itself ignores for a linked reference — it must not
		// hold the re-fetch off the way an unavailable read does.
		eng, api, _, _ := newTestEngine(t)
		api.getIssueErr = &APIError{StatusCode: http.StatusNotFound, Message: "issue not found"}
		got, err := eng.connectedIssues("o", "r", 9, "Fixes #4", nil)
		if err != nil {
			t.Fatalf("connectedIssues: a not-found answer failed the read: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("got %d connected issues, want none", len(got))
		}
	})
	t.Run("scope read", func(t *testing.T) {
		// A cross-repository reference pays the admission test the rest
		// of the file pays, and an unknown scope fails the re-fetch
		// rather than reading on (§forgejo/webhook/repository-roles).
		eng, api, _, _ := newTestEngine(t)
		api.issues[11] = testIssue(11, "open")
		api.listReposErr = errors.New("repository listing unavailable")
		_, err := eng.connectedIssues("o", "r", 9, "Fixes o/outcomes#11", nil)
		if err == nil {
			t.Error("connectedIssues succeeded, want the failed scope read reported")
		}
		if err != nil && !strings.Contains(err.Error(), "o/outcomes") {
			t.Errorf("scope failure %q does not name the repository it could not classify", err)
		}
		if n := api.callCount("GetIssue"); n != 0 {
			t.Errorf("GetIssue called %d time(s) with scope unknown, want 0", n)
		}
	})
	t.Run("blocking edge with scope unknown", func(t *testing.T) {
		// The leg that follows the delivery's blocking edges pays the same
		// test, so a repository whose scope cannot be established fails the
		// re-fetch — a hold-off naming the failure, never a merge
		// (§forgejo/webhook/repository-roles, s-git/maitred#298).
		eng, api, _, _ := newTestEngine(t)
		edge := testIssue(11, "open")
		edge.Repository = "o/outcomes"
		api.blocks[9] = []Issue{*edge}
		api.listReposErr = errors.New("repository listing unavailable")
		_, err := eng.connectedIssues("o", "r", 9, "No references here.", nil)
		if err == nil {
			t.Error("connectedIssues succeeded, want the failed scope read reported")
		}
		if err != nil && !strings.Contains(err.Error(), "o/outcomes") {
			t.Errorf("scope failure %q does not name the repository it could not classify", err)
		}
		if n := api.callCount("IssueDependencies"); n != 0 {
			t.Errorf("IssueDependencies called %d time(s) with scope unknown, want 0", n)
		}
	})
}

// TestConnectedIssuesReferenceAimsEveryReadAtTheAdmittedRepository: the
// repository a merge-relevant read is aimed at is the one the remit test
// admitted, not the one the returned object happens to name. The
// reference is the screened name, so the blockers read, the dedup key and
// the landing-set hop all address it — a forge answer naming another row,
// as an issue moved between repositories would, cannot put an unscreened
// cross-repository read back on the path that decides whether a landing
// set may merge (§forgejo/webhook/repository-roles,
// §forgejo/webhook/re-fetch, s-git/maitred#298).
func TestConnectedIssuesReferenceAimsEveryReadAtTheAdmittedRepository(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	api.repos = syncOutcomesRepos()
	grouping := testIssue(15, "open")
	grouping.Repository = "o/outcomes"
	api.blocks[11] = []Issue{*grouping}
	// The go-ahead label is what makes the connected issue worth a further
	// hop, so this is the path that reads where the object says it lives.
	moved := testIssue(11, "open")
	moved.Labels = []string{LabelAgenticSyncMerge}
	moved.Repository = "o/elsewhere" // no maitred role names this repository
	api.issues[11] = moved

	got, err := eng.connectedIssues("o", "r", 9, "Fixes o/outcomes#11", nil)
	if err != nil {
		t.Fatalf("connectedIssues: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d connected issues, want 1: %+v", len(got), got)
	}
	if got[0].Issue.Repository != "o/outcomes" {
		t.Errorf("connected issue repository = %q, want the admitted reference's",
			got[0].Issue.Repository)
	}
	if n := api.callCount("IssueDependencies:outcomes/11"); n != 1 {
		t.Errorf("IssueDependencies on the reference = %d, want 1", n)
	}
	if err := eng.fetchSyncSets(&State{ConnectedIssues: got}); err != nil {
		t.Fatalf("fetchSyncSets: %v", err)
	}
	if n := api.callCount("IssueBlocks:outcomes/11"); n != 1 {
		t.Errorf("IssueBlocks on the connected issue = %d, want 1", n)
	}
	if n := api.callCount("IssueBlocks:elsewhere/"); n != 0 {
		t.Errorf("IssueBlocks addressed a repository outside the remit %d time(s), want 0", n)
	}
}

// TestConnectedIssuesHandedListingIsReadNotEdited: a caller that hands
// the blocking-edge listing is not charged for reading it again, and the
// loop resolves a row naming no repository into the row it appends — the
// caller's listing stays as that caller read it, so a reuse after the
// call cannot describe state the callee edited
// (§forgejo/observability/the-warnings-a-forest-carries,
// §forgejo/client/operations).
func TestConnectedIssuesHandedListingIsReadNotEdited(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	edges := []Issue{{Number: 65, Title: "names none", State: "open", UpdatedAt: testUpdatedAt}}
	got, err := eng.connectedIssues("o", "r", 9, "Probe.", edges)
	if err != nil {
		t.Fatalf("connectedIssues: %v", err)
	}
	if len(got) != 1 || got[0].Issue.Repository != "o/r" {
		t.Fatalf("got %+v, want the one row resolved to the delivery's repository", got)
	}
	if n := api.callCount("IssueBlocks"); n != 0 {
		t.Errorf("IssueBlocks called %d time(s), want 0: the caller paid for the listing", n)
	}
	if n := api.callCount("IssueDependencies:r/65"); n != 1 {
		t.Errorf("IssueDependencies:r/65 called %d time(s), want 1: the row is read where it lives", n)
	}
	if edges[0].Repository != "" {
		t.Errorf("the call wrote Repository %q into the caller's listing, want it left as read", edges[0].Repository)
	}
}

// TestConnectedIssuesSkipsAreLogged: a skipped relation leaves a trace
// naming the resolved repository and number — identifiers only, never
// the body — so a hold-off or a merge whose relation was dropped is
// visible in the log rather than only in the grammar
// (§forgejo/webhook/re-fetch, s-git/maitred#185). Either relation is
// traced: the references the body names and the blocking-edge rows the
// delivery states.
func TestConnectedIssuesSkipsAreLogged(t *testing.T) {
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	prAsIssue := testIssue(9, "open")
	prAsIssue.IsPull = true
	api.issues[9] = prAsIssue
	outOfRemit := testIssue(12, "open")
	outOfRemit.Repository = "o/elsewhere" // no maitred role names this repository
	api.blocks[5] = []Issue{*outOfRemit}

	if _, err := eng.connectedIssues("o", "r", 5, "Fixes #99.\n\nFixes #9.\n\nCloses ../x#5", nil); err != nil {
		t.Fatalf("connectedIssues: %v", err)
	}
	out := log.String()
	for _, want := range []string{"skipping a closing reference whose issue answers not found", "o/r#99", "skipping a closing reference naming a pull request", "o/r#9", "skipping a closing reference whose repository names a path segment", "../x#5", "skipping a blocking-edge row from a repository outside the engine's remit", "o/elsewhere#12"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q does not contain %q", out, want)
		}
	}
}

// TestConnectedIssuesReferenceCap: the per-reference fan-out is
// bounded and a body that exceeds the bound cannot be read completely,
// so the read fails rather than answering with the rows it happened to
// collect: the first reference the loop can no longer pay for leaves a
// debug line and the re-fetch errors — a hold-off naming the failure,
// never a partial set presented as a complete one (§forgejo/webhook/re-fetch,
// s-git/maitred#185 review 1365).
func TestConnectedIssuesReferenceCap(t *testing.T) {
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	body := "Delivers a great many things."
	overflow := 20 + maxAutoCloseRefs
	for n := 20; n < 20+maxAutoCloseRefs+2; n++ {
		api.issues[n] = testIssue(n, "open")
		body += "\n\nFixes #" + strconv.Itoa(n)
	}
	got, err := eng.connectedIssues("o", "r", 9, body, nil)
	if err == nil {
		t.Fatalf("connectedIssues returned %d rows and no error, want the re-fetch to fail: a truncated read is not a complete one", len(got))
	}
	if got != nil {
		t.Errorf("connectedIssues returned %d rows beside the error, want none", len(got))
	}
	if n := api.callCount("GetIssue"); n != maxAutoCloseRefs {
		t.Errorf("GetIssue called %d time(s), want the cap %d", n, maxAutoCloseRefs)
	}
	out := log.String()
	for _, want := range []string{"skipping a closing reference beyond the reference cap", "o/r#" + strconv.Itoa(overflow)} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q does not contain %q", out, want)
		}
	}
}

// TestConnectedIssuesCapOverflowFailsTheReFetch: the adversarial body
// review 1365 reproduced — disposable references placed first exhaust
// the budget and the real delivery reference would be dropped, which
// under the previous shape answered "these are the connected issues"
// and let merge-or-wait land the member's delivery out of turn, the
// deliberate form of the fail-open #180 exists to close. The read
// fails closed instead: the failure mode is a hold-off, never a merge,
// whichever body writes it (§forgejo/webhook/re-fetch).
func TestConnectedIssuesCapOverflowFailsTheReFetch(t *testing.T) {
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))

	// Eight dangling references — each pays a GetIssue that answers 404
	// and spends the budget — then the genuine delivery reference, a
	// landing-set member the edges do not carry.
	body := "Delivers one member behind a wall of noise."
	for n := 9001; n < 9001+maxAutoCloseRefs; n++ {
		body += "\n\nCloses #" + strconv.Itoa(n)
	}
	api.issues[100] = testIssue(100, "open")
	body += "\n\nCloses #100"

	got, err := eng.connectedIssues("o", "r", 9, body, nil)
	if err == nil {
		t.Fatalf("connectedIssues returned %d rows and no error, want the re-fetch to fail: the survivor set of a truncated read must not be chosen by the body that is being read", len(got))
	}
	if n := api.callCount("GetIssue"); n != maxAutoCloseRefs {
		t.Errorf("GetIssue called %d time(s), want the cap %d", n, maxAutoCloseRefs)
	}
	if out := log.String(); !strings.Contains(out, "skipping a closing reference beyond the reference cap") || !strings.Contains(out, "o/r#100") {
		t.Errorf("log %q does not name the dropped reference o/r#100", out)
	}
}

// TestConnectedIssuesCapChargesOnlyPaidReferences: the budget buys API
// calls, so a reference that costs nothing — one a blocking-edge row
// already carries, or one refused before any URL is built — must not
// spend it. Otherwise a body whose first references all arrive as edges
// resolves nothing new and drops the first genuinely-new reference as
// "beyond the reference cap": the delivery reads as disconnected and
// merge-or-wait lands it out of turn, the fail-open #180 exists to fix
// (§forgejo/webhook/re-fetch, s-git/maitred#185 review 1338).
func TestConnectedIssuesCapChargesOnlyPaidReferences(t *testing.T) {
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))

	// Eight blocking-edge rows, the same eight named in the body, and
	// one reference the edges do not carry.
	var edges []Issue
	body := "Delivers eight members and one more."
	for n := 20; n < 20+maxAutoCloseRefs; n++ {
		api.issues[n] = testIssue(n, "open")
		edges = append(edges, *testIssue(n, "open"))
		body += "\n\nFixes #" + strconv.Itoa(n)
	}
	api.issues[100] = testIssue(100, "open")
	body += "\n\nFixes #100"
	api.blocks[9] = edges

	got, err := eng.connectedIssues("o", "r", 9, body, nil)
	if err != nil {
		t.Fatalf("connectedIssues: %v", err)
	}
	if len(got) != maxAutoCloseRefs+1 {
		t.Fatalf("got %d connected issues, want the %d edge rows plus the new reference: %+v", len(got), maxAutoCloseRefs, got)
	}
	last := got[len(got)-1]
	if last.Issue.Number != 100 {
		t.Errorf("last row = %s#%d, want o/r#100: the new reference must be resolved, not dropped by the cap", last.Issue.Repository, last.Issue.Number)
	}
	// The eight references dedup against the edge rows and pay nothing;
	// only the new reference costs a read.
	if n := api.callCount("GetIssue"); n != 1 {
		t.Errorf("GetIssue called %d time(s), want 1", n)
	}
	if out := log.String(); strings.Contains(out, "beyond the reference cap") {
		t.Errorf("log %q records a cap truncation, want none: no reference here costs a read", out)
	}
}

// TestHandler_Reconcile_SyncIssueDispatchesTheSet: the sweep is the
// backstop — reconciling an open sync issue whose members are all
// closed or approved-and-opted-in dispatches sync, recorded against
// the set's declared digest; a second sweep at the unchanged set state is
// suppressed (§forgejo/decisions/sync-set, §forgejo/reconciliation).
func TestHandler_Reconcile_SyncIssueDispatchesTheSet(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (sync for the sweep's sync issue)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) {
		t.Fatalf("sync watermark = %+v, want sync", w)
	}
	if w.Revision == issueRevision(api.issues[11]) {
		t.Error("sync watermark must record the set's declared digest, not the grouping issue's own revision")
	}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Errorf("got %d tasks after the second sweep, want 1 (unchanged set state)", len(tasks))
	}

	// A member PR moving changes the set's declared digest: the sweep re-fires.
	api.pulls[9].HeadSHA = "sha-9-v2"
	api.reviews[9] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: "sha-9-v2", SubmittedAt: testUpdatedAt}}
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 2 {
		t.Errorf("got %d tasks after the set state moved, want 2 (the set's declared digest re-fires the dispatch)", len(tasks))
	}
}

// TestHandler_Reconcile_PullRequestRowIsNoSetMember: a pull request found
// among a grouping issue's blockers is read as absent — it is no member,
// so the set is judged on the issues beside the row and the sweep lands
// it, and the log names the reference it dropped
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch,
// s-git/maitred#211, s-git/maitred#213).
func TestHandler_Reconcile_PullRequestRowIsNoSetMember(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	prAsIssue := testIssue(9, "open")
	prAsIssue.IsPull = true
	api.deps[11] = []Issue{*api.issues[4], *testIssue(5, "closed"), *prAsIssue}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the sync dispatch over the issue members alone", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	if !strings.Contains(log.String(), "dropping a pull-request row") || !strings.Contains(log.String(), "o/r#9") {
		t.Errorf("log does not name the dropped reference o/r#9:\n%s", log.String())
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) {
		t.Errorf("sync watermark = %+v, want sync recorded", w)
	}
}

// TestHandler_IssueClosed_CascadeEmitsSyncSetCandidate: closing a
// member routes its outbound edge into the grouping issue — the
// cascade emits the sync-set candidate and the set's evaluation
// dispatches (§forgejo/decisions/sync-set,
// §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeEmitsSyncSetCandidate(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	api.issues[7] = testIssue(7, "closed")
	api.blocks[7] = []Issue{*api.issues[11]}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (the sync-set candidate from the walk)", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	// The gate holds the set read back only where the graph shows the
	// set cannot be ready: here its members are opted in, so the set
	// is read and decided as before
	// (§forgejo/decisions/sync-set).
	if n := api.callCount("GetIssue:outcomes/11"); n == 0 {
		t.Error("the set was never read: the walk's gate must not hold back a set whose members are all opted in")
	}
}

// TestHandler_Reconcile_SyncMemberReadsItsFirstOpenPR: the
// one-delivery-per-member authoring contract — where a member
// nonetheless stands with several open pull requests auto-closing it,
// the set reads it through the first one in the repository listing and
// the second does not hold the set
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch).
func TestHandler_Reconcile_SyncMemberReadsItsFirstOpenPR(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	first := api.pulls[9]              // open, mergeable, approved at head, auto-closes member 4
	second := testPR(12, "open", true) // open and mergeable, but no reviews at all
	second.Body = "Another delivery.\n\nFixes #4"
	first.Body = "The delivery.\n\nFixes #4"
	api.pulls[12] = second
	api.openPulls["r"] = []PullRequest{*first, *second}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1: the member is ready through its first open PR", len(tasks))
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) {
		t.Errorf("sync watermark = %+v, want sync at the set's declared digest", w)
	}
}

// TestHandler_Reconcile_SyncSetFindsMemberPRsThroughAutoCloseReferences:
// the shape the live sets stand in (s-git/maitred#171). Each member
// delivers through an open, mergeable, approved-at-head pull request
// that auto-closes the member in its body — the pull-request-side
// relation the forge honours when the delivery merges — and no
// PR-to-issue blocking edge exists anywhere: no open pull request
// stands in either member's dependency rows, and the predicate reads
// neither the members' dependencies nor the pull requests' blocks.
// The set dispatches; strip the references from the bodies and the
// same set reads as not ready and holds off silently, at no new
// watermark (§forgejo/decisions/sync-set).
func TestHandler_Reconcile_SyncSetFindsMemberPRsThroughAutoCloseReferences(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.repos = syncOutcomesRepos()
	memberA := testIssue(4, "open")
	memberA.Labels = append(memberA.Labels, LabelAgenticSyncMerge)
	memberB := testIssue(6, "open")
	memberB.Labels = append(memberB.Labels, LabelAgenticSyncMerge)
	set := testIssue(11, "open")
	set.Labels = append(set.Labels, LabelSync)
	set.Repository = "o/outcomes"
	api.issues[4] = memberA
	api.issues[6] = memberB
	api.issues[11] = set
	api.deps[11] = []Issue{*memberA, *memberB}
	// No PR-to-issue blocking edge: neither member's dependency rows
	// hold an open pull request.
	api.deps[4] = nil
	api.deps[6] = nil
	prA := testPR(9, "open", true)
	prA.Body = "Retires the widget.\n\nFixes #4"
	prB := testPR(12, "open", true)
	prB.Body = "Wires the gadget.\n\nFixes o/r#6"
	api.pulls[9] = prA
	api.pulls[12] = prB
	api.openPulls["r"] = []PullRequest{*prA, *prB}
	api.reviews[9] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: prA.HeadSHA, SubmittedAt: testUpdatedAt}}
	api.reviews[12] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: prB.HeadSHA, SubmittedAt: testUpdatedAt}}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the sync dispatch — the predicate must find the deliveries through the auto-close references, not through an edge nobody records: %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=sync repo=o/outcomes kind=issue number=11") {
		t.Errorf("prompt = %q, want the sync dispatch for o/outcomes issue 11", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionSync) {
		t.Fatalf("sync watermark = %+v, want sync", w)
	}
	// The read the retired edge would have required is never performed:
	// the member dependency rows are not consulted for a pull request.
	if n := api.callCount("IssueDependencies:r/4"); n != 0 {
		t.Errorf("IssueDependencies on member 4 called %d times, want 0: the predicate reads the relation from the pull-request side", n)
	}
	if n := api.callCount("IssueDependencies:r/6"); n != 0 {
		t.Errorf("IssueDependencies on member 6 called %d times, want 0", n)
	}

	// An unchanged set does not re-fire.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Errorf("got %d tasks after the second sweep, want 1", len(tasks))
	}

	// Without the references the predicate no longer sees the
	// deliveries: the set holds off silently.
	bareA := testPR(9, "open", true)
	bareB := testPR(12, "open", true)
	api.openPulls["r"] = []PullRequest{*bareA, *bareB}
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Errorf("got %d tasks after the references went away, want 1: a member with no auto-closing pull request has no delivery", len(tasks))
	}
}

// TestPRAutoClosesIssue pins the matcher against the forge's own
// reference semantics: the default closing keywords, keyword and
// reference adjacent (a colon and a space allowed between them), the
// #N form resolved in the pull request's own repository and the
// owner/repo#N form resolved across repositories
// (https://forgejo.org/docs/latest/user/linked-references/,
// §forgejo/decisions/sync-set).
func TestPRAutoClosesIssue(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"bare same-repo reference", "Summary.\n\nFixes #4", true},
		{"qualified same-repo reference", "Summary.\n\nFixes o/r#4", true},
		{"keyword closes", "closes #4", true},
		{"keyword closed", "closed #4", true},
		{"keyword close", "close #4", true},
		{"keyword fix", "fix #4", true},
		{"keyword fixed", "fixed #4", true},
		{"keyword resolve", "resolve #4", true},
		{"keyword resolves", "resolves #4", true},
		{"keyword resolved", "resolved #4", true},
		{"case insensitive", "FIXES #4", true},
		{"colon form", "Fixes: #4", true},
		{"reference later in body", "See #9 for context.\n\nThis branch fixes #4 in passing.", true},
		{"reference on the next line", "Fixes #5\nFixes #4", true},
		{"other issue", "Fixes #5", false},
		{"other repository", "Fixes o/other#4", false},
		{"no keyword", "Delivers #4", false},
		{"keyword not adjacent", "Fixes the issue #4", false},
		{"non-closing keyword", "reopens #4", false},
		{"number prefix only", "Fixes #40", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := prAutoClosesIssue(tc.body, "o/r", "o/r", 4); got != tc.want {
				t.Errorf("prAutoClosesIssue(%q, o/r, o/r, 4) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// TestHandler_IssueClosed_SyncCandidateOnMislabelledIssueDispatchesNothing:
// a grouping issue misauthorised with the sync label alongside
// outcome claims two kinds, and the sweep's row names that conflict
// instead of letting label enumeration order pick a prompt — the
// sweep being the set's only backstop. The sibling cascade guard
// holds here too: nothing is enqueued and no watermark is recorded
// against sync, so the queue and the decision log cannot disagree
// (§forgejo/decisions/sync-set, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_SyncCandidateOnMislabelledIssueDispatchesNothing(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	api.issues[11].Labels = append(api.issues[11].Labels, LabelOutcome) // sync + outcome: authoring error
	api.issues[4] = testIssue(4, "closed")                              // fully unblocked: the outcome branch dispatches
	api.deps[11] = []Issue{*api.issues[4], *api.issues[5]}
	api.issues[7] = testIssue(7, "closed")
	api.blocks[7] = []Issue{*api.issues[11]}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none: a grouping issue claiming two kinds dispatches neither %s nor %s",
			len(tasks), ActionWrapUp, ActionSync)
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a forked candidate must not mark sync done", w)
	}
}

// TestHandler_Reconcile_MislabelledGroupingIssueDispatchesNothing:
// the sweep is the set's only backstop, and the reproduction the
// review describes is this row — a grouping issue carrying sync
// alongside outcome must never take the outcome branch, whose
// watermark would record wrap-up against a set that then never
// lands. The kind conflict is named and nothing is dispatched
// (§forgejo/decisions/sync-set, §forgejo/reconciliation).
func TestHandler_Reconcile_MislabelledGroupingIssueDispatchesNothing(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	api.issues[11].Labels = append(api.issues[11].Labels, LabelOutcome) // sync + outcome: authoring error
	api.issues[4] = testIssue(4, "closed")                              // every member closed: the outcome branch would dispatch
	api.deps[11] = []Issue{*api.issues[4], *api.issues[5]}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: the sync row is tested before the kind it conflicts with, not after it", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil && w.Action == string(ActionWrapUp) {
		t.Errorf("watermark = %+v, want none naming wrap-up: the grouping issue's set would never land", w)
	}
}

// TestHandler_IssueClosed_CascadeSkipsSetStalledOnAHuman: a sync
// issue is a permanent neighbour of its members' forests while the
// set is authoring, so the walk must not pay the set read — the
// grouping issue, its dependency rows, and per open member its
// dependencies, PR and reviews — on every closure. An open member
// without the member label is a member awaiting a human, which the
// graph states for free: no candidate, no set read, and the sweep
// stays the backstop (§forgejo/decisions/sync-set,
// §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeSkipsSetStalledOnAHuman(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)
	api.issues[5] = testIssue(5, "open") // open, unlabelled: a member awaiting a human
	api.deps[11] = []Issue{*api.issues[4], *api.issues[5]}
	api.issues[7] = testIssue(7, "closed")
	api.blocks[7] = []Issue{*api.issues[11]}

	rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: a set stalled on a human is not ready", len(tasks))
	}
	// The fake records each call as "<op>:<repo name>/<number>".
	for _, op := range []string{"GetIssue:outcomes/11", "GetPullRequest:r/9", "ListPullRequestReviews:r/9"} {
		if n := api.callCount(op); n != 0 {
			t.Errorf("%s called %d time(s): a set the graph already shows stalled on a member awaiting a human must not be read", op, n)
		}
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("sync watermark = %+v, want none: nothing was dispatched", w)
	}
}

// TestHandler_Reconcile_SyncIssueInadmissibleWithoutOutcomesRole: a
// sync issue in a repository holding no outcomes role is not
// dispatched — sync is admissible by the outcomes role of the
// repository holding the grouping issue alone
// (§forgejo/webhook/repository-roles).
func TestHandler_Reconcile_SyncIssueInadmissibleWithoutOutcomesRole(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	syncSetFixtures(api)
	api.issues[11].Repository = "o/r" // a work-item repository, no outcomes role

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none: sync is inadmissible without the outcomes role", len(tasks))
	}
}

// TestHandler_Sync_NoPrompt_HoldsOffWithoutWatermark: with no canned
// prompt configured for sync the action cannot fire, and the failure
// says so: nothing is enqueued and no watermark is recorded, so the
// sweep retries — the activation shape decompose already takes
// (§forgejo/config/canned-prompts, §forgejo/webhook/the-pipeline).
func TestHandler_Sync_NoPrompt_HoldsOffWithoutWatermark(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	cfg := testConfig()
	delete(cfg.Actions, string(ActionSync))
	eng.cfg = cfg
	api.repos = syncOutcomesRepos()
	syncSetFixtures(api)

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/outcomes", Kind: KindIssue, Number: 11, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks with no sync prompt configured, want none", len(tasks))
	}
	w, err := store.Load(Key{Repo: "o/outcomes", Kind: KindIssue, Number: 11})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a dispatch that cannot fire must not mark itself done", w)
	}
}

// directPRSetFixtures wires the shape a grouping issue's blockers can
// still hold from before s-git/maitred#171: the pull request's row
// standing among the grouping issue's blockers. A pull request is a
// delivery, never a member, so the assembly drops the row and every
// path below reads the set as the issues beside it
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch).
func directPRSetFixtures(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store, *bytes.Buffer) {
	t.Helper()
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var log bytes.Buffer
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewJSONHandler(&log, nil)))
	api.repos = syncOutcomesRepos()

	syncIssue := testIssue(11, "open")
	syncIssue.Labels = []string{LabelSync}
	syncIssue.Repository = "o/outcomes"
	closedMember := testIssue(5, "closed")
	pr := testPR(9, "open", true)
	pr.Labels = []string{LabelAgenticSyncMerge}
	prAsIssue := testIssue(9, "open")
	prAsIssue.IsPull = true
	prAsIssue.Labels = []string{LabelAgenticSyncMerge}
	api.issues[11] = syncIssue
	api.issues[5] = closedMember
	api.pulls[9] = pr
	api.reviews[9] = []Review{{Event: ReviewApproved, Author: "bob", CommitID: pr.HeadSHA, SubmittedAt: testUpdatedAt}}
	api.blocks[9] = []Issue{*syncIssue} // the PR blocks the grouping issue itself
	api.deps[11] = []Issue{*closedMember, *prAsIssue}
	return eng, api, q, store, &log
}

// TestHandler_PRReviewed_DirectPRRowDispatchesNeitherSetNorMerge: a pull
// request among a grouping issue's blockers is read as absent, so the
// approval neither joins the PR to the set nor emits the set from that
// row, and the merge holds off on the seat the body leaves empty. The
// sweep stays the set's backstop
// (§forgejo/decisions/sync-set, s-git/maitred#211, s-git/maitred#213).
func TestHandler_PRReviewed_DirectPRRowDispatchesNeitherSetNorMerge(t *testing.T) {
	eng, _, q, store, log := directPRSetFixtures(t)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: the row names no set and the body names no opt-in %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("PR watermark = %+v, want none: the approval held off", w)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, LabelAgenticAutoMerge) {
		t.Errorf("approval hold-off %q does not name the merge opt-in the delivery's body never names", reason)
	}
}

// TestHandler_PRReviewed_DirectPRRowOfUnreadySetDispatchesNothing:
// the row is read as absent whatever the set's readiness, so the approval
// reaches the ordinary gate and finds the grouping issue's open member
// holding it: nothing dispatches, and the reason names that work
// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate,
// s-git/maitred#211).
func TestHandler_PRReviewed_DirectPRRowOfUnreadySetDispatchesNothing(t *testing.T) {
	eng, api, q, store, log := directPRSetFixtures(t)
	stray := testIssue(12, "open") // open, unlabelled: a member awaiting a human
	api.issues[12] = stray
	api.deps[11] = append(api.deps[11], *stray)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none: an unready set dispatches nothing and merges nothing %+v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("PR watermark = %+v, want none: the approval held off", w)
	}
	if reason := reasonFor(t, log, "o/r/pr/9"); !strings.Contains(reason, "o/r#12") {
		t.Errorf("approval hold-off %q does not name the open work the gate found", reason)
	}
}

// TestHandler_PRReviewed_DirectPRMemberOfRetiredSetMerges: the other
// reading of the direct edge, pinned beside it. With the grouping issue
// closed — the set landed or retired — there is no set whose decision to
// wait for, and the approval decides on through the merge gate like any
// other PR (§forgejo/decisions/sync-set).
func TestHandler_PRReviewed_DirectPRMemberOfRetiredSetMerges(t *testing.T) {
	eng, api, q, store, _ := directPRSetFixtures(t)
	api.issues[11].State = "closed"
	api.blocks[9] = []Issue{*api.issues[11]}
	// The retirement leaves the delivery's set membership stale, not
	// gating — but merging on its own is still opt-in, and the
	// opt-in's only seat is a delivered issue's label: the pull
	// request's own labels wait on a human
	// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate,
	// s-git/maitred#179, s-git/maitred#228).
	optedInDelivery(api.pulls[9], api, 4)
	h := NewHandler(eng, "s3cret", nil)

	rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "approved", prPayload("o/r", 9, "approved")))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (merge-or-wait for the retired member's PR); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action=merge-or-wait repo=o/r kind=pr number=9") {
		t.Errorf("prompt = %q, want merge-or-wait for o/r PR 9", tasks[0].Prompt)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w == nil || w.Action != string(ActionMergeOrWait) || !slotIsDigest(w.Revision) {
		t.Errorf("PR watermark = %+v, want merge-or-wait recorded at the digest of the inputs the merge row declares", w)
	}
}

// --- Forest teardown (§forgejo/decisions/forest-teardown) --------------

// teardownRootIssue returns an open root in the given repository carrying
// both reserved labels (§forgejo/decisions/forest-teardown).
func teardownRootIssue(repo string, number int) *Issue {
	return &Issue{
		Number: number, State: "open", UpdatedAt: testUpdatedAt,
		Repository: repo, Labels: []string{LabelIdeation, LabelTeardownForest},
		HTMLURL: "https://forge.example.com/" + repo + "/issues/" + strconv.Itoa(number),
	}
}

// forestMember is the issue a teardown root blocks: a standing forest,
// which is what makes the teardown dispatchable at all
// (§forgejo/decisions/forest-teardown).
func forestMember(repo string, number int) Issue {
	return Issue{Number: number, State: "open", Repository: repo}
}

// forestTracker is the root's tracker: a member by the root's membership
// edge, and the one member the teardown order spares — so its edge keeps
// standing after every deletable member is gone
// (§forgejo/decisions/forest-teardown, s-git/maitred#173).
func forestTracker(repo string, number int) Issue {
	return Issue{Number: number, State: "open", Repository: repo, Labels: []string{LabelOutcome}}
}

// TestHandler_TeardownEventPath_DispatchesTeardown: opening, editing or
// labelling an open root that carries the teardown label dispatches
// teardown-forest and records the watermark — the teardown row wins over
// the root's decompose row (§forgejo/decisions/forest-teardown).
func TestHandler_TeardownEventPath_DispatchesTeardown(t *testing.T) {
	for _, typ := range []EventType{EventIssueOpened, EventIssueEdited, EventIssueLabelsChanged} {
		t.Run(string(typ), func(t *testing.T) {
			eng, api, q, store := newOutcomesEngine(t)
			api.issues[7] = teardownRootIssue("o/out", 7)
			api.blocks[7] = []Issue{forestMember("o/out", 8)}

			eng.HandleEvent(Event{Type: typ, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "alice"})

			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want the one teardown dispatch: %v", len(tasks), tasks)
			}
			if !strings.Contains(tasks[0].Prompt, "action="+string(ActionTeardownForest)) {
				t.Errorf("prompt = %q, want the teardown-forest action", tasks[0].Prompt)
			}
			w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
			if err != nil {
				t.Fatalf("load watermark: %v", err)
			}
			if w == nil || w.Action != string(ActionTeardownForest) {
				t.Errorf("watermark = %+v, want teardown-forest at the current revision", w)
			}
		})
	}
}

// TestHandler_TeardownSweepRefiresWhileTheForestStands pins the sweep's
// pacing at the engine: while the label stands on an open root the
// sweep dispatches again, so a teardown that died half way through is
// retried rather than remembered as done — spaced, like every
// state-governed re-fire, by the re-fire bound of one dispatch per
// reconcile interval (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/loop-prevention).
func TestHandler_TeardownSweepRefiresWhileTheForestStands(t *testing.T) {
	eng, api, q, _ := newOutcomesEngine(t)
	api.issues[7] = teardownRootIssue("o/out", 7)
	api.blocks[7] = []Issue{forestMember("o/out", 8)}

	for i := 0; i < 2; i++ {
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "maitred"})
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks across two sweeps inside one interval, want 1 (the re-fire is bounded): %v", len(tasks), tasks)
	}
	// The interval the bound waits out is spent: the forest standing
	// is the state that calls for the order again.
	key := Key{Repo: "o/out", Kind: KindIssue, Number: 7}
	eng.stampReFireAt(key, ActionTeardownForest, "",
		digestFor(ActionTeardownForest, Event{}, State{Issue: api.issues[7], Blocked: api.blocks[7]}),
		time.Now().Add(-eng.cfg.ReconcileInterval-time.Minute))
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "maitred"})
	tasks = q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks after the interval is spent, want 2: %v", len(tasks), tasks)
	}
	for _, task := range tasks {
		if !strings.Contains(task.Prompt, "action="+string(ActionTeardownForest)) {
			t.Errorf("prompt = %q, want the teardown-forest action", task.Prompt)
		}
	}
}

// TestHandler_TeardownOutsideTheOutcomesRole pins the role boundary: the
// label on a root in a repository holding no outcomes role dispatches
// nothing, because teardown is the decomposer's work and the decomposer
// has no remit there (§forgejo/webhook/repository-roles).
func TestHandler_TeardownOutsideTheOutcomesRole(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.issues[7] = teardownRootIssue("o/r", 7)
	api.blocks[7] = []Issue{forestMember("o/r", 8)}

	eng.HandleEvent(Event{Type: EventIssueLabelsChanged, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"})

	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none outside the outcomes role: %v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a hold-off marks nothing done", w)
	}
}

// TestHandler_TeardownEmptyForestCostsNoAgentRun: the engine can see
// whether the root blocks anything, so an empty forest dispatches no
// agent at all — the re-firing ends where the forest does, and
// a label standing on a root that never had a forest costs nothing
// (§forgejo/decisions/forest-teardown,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestHandler_TeardownEmptyForestCostsNoAgentRun(t *testing.T) {
	eng, api, q, store := newOutcomesEngine(t)
	api.issues[7] = teardownRootIssue("o/out", 7)
	api.blocks[7] = nil

	for i := 0; i < 2; i++ {
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "maitred"})
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: an empty forest is not work: %v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a hold-off marks nothing done", w)
	}
	if n := api.callCount("IssueBlocks:out/7"); n != 2 {
		t.Errorf("IssueBlocks on the root called %d time(s), want one hop per sweep", n)
	}
}

// TestHandler_TeardownSparedTrackerCostsNoAgentRun: a teardown that
// deleted every member leaves the tracker standing by the order's own
// rule, and that spared member must not re-fire the order — the count
// the engine reads excludes trackers, so a forest reduced to its tracker
// costs no further agent runs on the sweep or the event path
// (§forgejo/decisions/forest-teardown, s-git/maitred#173).
func TestHandler_TeardownSparedTrackerCostsNoAgentRun(t *testing.T) {
	eng, api, q, store := newOutcomesEngine(t)
	api.issues[7] = teardownRootIssue("o/out", 7)
	api.blocks[7] = []Issue{forestTracker("o/out", 30)}

	for i := 0; i < 2; i++ {
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "maitred"})
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want none: a spared tracker is not a forest to delete: %v", len(tasks), tasks)
	}
	w, err := store.Load(Key{Repo: "o/out", Kind: KindIssue, Number: 7})
	if err != nil {
		t.Fatalf("load watermark: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want none: a hold-off marks nothing done", w)
	}

	// The event path decides identically: an edit to a root whose only
	// remaining member is the spared tracker dispatches nothing.
	eng.HandleEvent(Event{Type: EventIssueEdited, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "alice"})
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks after an edit, want none: %v", len(tasks), tasks)
	}
}

// TestHandler_TeardownStillDispatchesBesideTheTracker: the exclusion is
// an exclusion, not a veto — a member the order would delete beside the
// spared tracker is still a standing forest, and the sweep dispatches
// (§forgejo/decisions/forest-teardown, s-git/maitred#173).
func TestHandler_TeardownStillDispatchesBesideTheTracker(t *testing.T) {
	eng, api, q, _ := newOutcomesEngine(t)
	api.issues[7] = teardownRootIssue("o/out", 7)
	api.blocks[7] = []Issue{forestTracker("o/out", 30), forestMember("o/out", 8)}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "maitred"})

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1: a deletable member beside the tracker is a standing forest: %v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action="+string(ActionTeardownForest)) {
		t.Errorf("prompt = %q, want the teardown-forest action", tasks[0].Prompt)
	}
}

// TestHandler_RootPerformsNoForestHop pins the cost boundary: the
// forest hop belongs to the teardown emptiness test and the digest
// gate alone. A root without the teardown label pays exactly one
// digest computation — the gate's enumeration of the forest — and no
// other hop, so the emptiness test adds no fetch to the curation path
// (§forgejo/webhook/re-fetch, §forgejo/decisions/actionable-state-digest).
// The one hop the curation path does not pay, the drawing after it does:
// the redraw of the forest this root is needs the pairing read that names
// its tracker, and that is the whole of its cost in reads of the root
// (§forgejo/reconciliation/the-tracker-block, s-git/maitred#274).
func TestHandler_RootPerformsNoForestHop(t *testing.T) {
	eng, api, q, _ := newOutcomesEngine(t)
	api.issues[7] = &Issue{
		Number: 7, State: "open", UpdatedAt: testUpdatedAt,
		Repository: "o/out", Labels: []string{LabelIdeation},
		HTMLURL: "https://forge.example.com/o/out/issues/7",
	}

	eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/out", Kind: KindIssue, Number: 7, Sender: "alice"})

	if tasks := q.all(); len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)) {
		t.Fatalf("want the one decompose dispatch, got %+v", tasks)
	}
	if n := api.callCount("IssueBlocks:out/7"); n != 2 {
		t.Errorf("IssueBlocks on the root called %d time(s), want the gate's one digest computation and the redraw's one pairing read, with no teardown emptiness test beside them", n)
	}
}

// TestHandler_ReviewFanOut_EndToEnd: a PR opened dispatches one task
// per configured lens — distinct dedup keys, each task named by the
// lens's declared login, and the lens timeout — and records one
// subject slot per lens while leaving the main slot alone; the
// following fix-feedback dispatch writes the main slot and keeps the
// slots (§forgejo/decisions/review-lenses,
// §forgejo/state/watermark, §forgejo/webhook/the-pipeline).
func TestHandler_ReviewFanOut_EndToEnd(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.Reviews = []ReviewLens{
		{Identity: "lens-a", Prompt: "/pr-review-a {{.PRURL}}", Timeout: 30 * time.Minute},
		{Identity: "lens-b", Prompt: "/pr-review-b {{.PRURL}}", Timeout: 30 * time.Minute},
	}
	h := NewHandler(eng, "s3cret", nil)
	api.pulls[9] = testPR(9, "open", true)

	serve(t, h, signedRequest(t, "s3cret", "pull_request", "opened", prPayload("o/r", 9, "opened")))

	tasks := q.all()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want one per lens: %+v", len(tasks), tasks)
	}
	for i, lens := range eng.cfg.Reviews {
		task := tasks[i]
		if task.Persona != lens.Identity {
			t.Errorf("task %d persona = %q, want the lens's declared login %q", i, task.Persona, lens.Identity)
		}
		if task.Timeout != 1800 {
			t.Errorf("task %d timeout = %d, want the lens timeout in seconds", i, task.Timeout)
		}
		if !strings.Contains(task.DedupKey, "review-"+lens.Identity+"-") {
			t.Errorf("task %d dedup key = %q, want the lens identity carried", i, task.DedupKey)
		}
	}
	w, err := store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, lens := range eng.cfg.Reviews {
		if w.Subjects[lens.Identity].Action != string(ActionReview) || !slotIsDigest(w.Subjects[lens.Identity].Revision) {
			t.Errorf("subject slot %q = %+v, want review recorded at that lens's own digest", lens.Identity, w.Subjects[lens.Identity])
		}
	}
	if w.Action != "" {
		t.Errorf("main slot = %+v, want it untouched by a fan-out", *w)
	}

	// The chain closes with a rejection: fix-feedback lands in the
	// main slot, and the lens slots survive it.
	api.reviews[9] = []Review{
		{Author: "lens-a", Event: ReviewChangesRequested, CommitID: "sha-9"},
		{Author: "lens-b", Event: ReviewChangesRequested, CommitID: "sha-9"},
	}
	serve(t, h, signedRequest(t, "s3cret", "pull_request_review_rejected", "rejected", prPayload("o/r", 9, "rejected")))
	w, err = store.Load(Key{Repo: "o/r", Kind: KindPR, Number: 9})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w.Action != string(ActionFixFeedback) || !slotIsDigest(w.Revision) {
		t.Errorf("main slot = %+v, want fix-feedback recorded at the digest of the inputs it declares", *w)
	}
	for _, lens := range eng.cfg.Reviews {
		if _, ok := w.Subjects[lens.Identity]; !ok {
			t.Errorf("subject slot %q lost when fix-feedback was written", lens.Identity)
		}
	}
}

// vipMergeFixtures is mergeGateFixtures with the gate open: the PR is
// approved at head by the one lens and its connected issue is blocked only
// by that closed issue and the PR itself, so merge-or-wait dispatches at the
// first delivery rather than being swallowed by a watermark. Labels are set
// by the calling test — the vip label is read at scheduling, never from what
// the graph carried earlier (§forgejo/webhook/vip-priority).
func vipMergeFixtures(t *testing.T) (*Engine, *fakeAPI, *fakeQueue, *Store) {
	t.Helper()
	api := newFakeAPI()
	q := &fakeQueue{}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	api.pulls[9] = testPR(9, "open", true)
	// The delivered issue carries the merge opt-in, the only seat
	// (§forgejo/decisions/merge-gate, s-git/maitred#228).
	api.pulls[9].Body = "Delivers issue 7.\n\nFixes #7"
	api.issues[7] = testIssue(7, "open")
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.blocks[9] = []Issue{*testIssue(7, "open")}
	prSelf := testIssue(9, "open")
	prSelf.IsPull = true
	api.deps[7] = []Issue{*testIssue(3, "closed"), *prSelf}
	return eng, api, q, store
}

// TestHandler_PRReviewed_VIPMergeDispatchesAtTeacher: the merge dispatch
// carries the tier the label dictates — the pull request's own label, the
// label on the issue it delivers, and the label on the tracker gating that
// issue's forest each lift it, and an unlabelled chain leaves the queue's
// default (§forgejo/webhook/vip-priority, §forgejo/decisions/merge-gate).
func TestHandler_PRReviewed_VIPMergeDispatchesAtTeacher(t *testing.T) {
	cases := []struct {
		name  string
		label func(*fakeAPI)
		want  string
	}{
		{
			name:  "no carrier wears the label",
			label: func(*fakeAPI) {},
			want:  "",
		},
		{
			name: "the pull request carries vip",
			label: func(api *fakeAPI) {
				api.pulls[9].Labels = append(api.pulls[9].Labels, LabelVIP)
			},
			want: PriorityTeacher,
		},
		{
			name: "the issue the pull request delivers carries vip",
			label: func(api *fakeAPI) {
				api.issues[7].Labels = append(api.issues[7].Labels, LabelVIP)
				api.blocks[9][0].Labels = api.issues[7].Labels // the delivery's row
			},
			want: PriorityTeacher,
		},
		{
			// The delivered issue is gated by its forest's tracker, which
			// wears the label and is itself gated by the root the whole
			// forest shares, so the tracker's label is the member's tier
			// (§forgejo/webhook/vip-priority).
			name: "the forest tracker of the delivered issue carries vip",
			label: func(api *fakeAPI) {
				root := vipRootIssue(2, "closed")
				prSelf := testIssue(9, "open")
				prSelf.IsPull = true
				api.deps[7] = []Issue{vipTrackerIssue(5, "closed", true), root, *prSelf}
				api.deps[5] = []Issue{root}
			},
			want: PriorityTeacher,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, _ := vipMergeFixtures(t)
			tc.label(api)
			h := NewHandler(eng, "s3cret", nil)

			rec := serve(t, h, signedRequest(t, "s3cret", "pull_request_review_approved", "", prPayload("o/r", 9, "")))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 (merge-or-wait)", len(tasks))
			}
			if !strings.Contains(tasks[0].Prompt, "action=merge-or-wait") {
				t.Errorf("prompt = %q, want merge-or-wait", tasks[0].Prompt)
			}
			if tasks[0].Priority != tc.want {
				t.Errorf("priority = %q, want %q", tasks[0].Priority, tc.want)
			}
		})
	}
}

// TestHandler_Reconcile_VIPIssueAndTracker: the sweep's dispatch carries
// the tier the label dictates — the issue's own vip label, and the label
// on the tracker gating its forest, both read at scheduling time
// (§forgejo/webhook/vip-priority).
func TestHandler_Reconcile_VIPIssueAndTracker(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeAPI)
		want  string
	}{
		{
			name:  "the issue carries no label",
			setup: func(*fakeAPI) {},
			want:  "",
		},
		{
			name: "the issue carries vip",
			setup: func(api *fakeAPI) {
				api.issues[7].Labels = append(api.issues[7].Labels, LabelVIP)
			},
			want: PriorityTeacher,
		},
		{
			name: "the forest tracker gating the issue carries vip",
			setup: func(api *fakeAPI) {
				api.deps[7] = []Issue{vipTrackerIssue(5, "closed", true), vipRootIssue(2, "closed")}
				api.deps[5] = []Issue{vipRootIssue(2, "closed")}
			},
			want: PriorityTeacher,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, _ := newTestEngine(t)
			api.issues[7] = testIssue(7, "open")
			api.deps[7] = []Issue{*testIssue(3, "closed")}
			tc.setup(api)

			eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 7})

			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 (the sweep's row for the issue)", len(tasks))
			}
			if !strings.Contains(tasks[0].Prompt, "kind=issue number=7") {
				t.Errorf("prompt = %q, want a dispatch for o/r#7", tasks[0].Prompt)
			}
			if tasks[0].Priority != tc.want {
				t.Errorf("priority = %q, want %q", tasks[0].Priority, tc.want)
			}
		})
	}
}

// TestHandler_IssueLabelsChanged_VIPRemovedTakesEffectNextScheduling:
// the label is judged at the moment of scheduling and never cached in
// engine state, so removing vip leaves the next dispatch at the queue's
// default tier and re-applying it lifts that tier again
// (§forgejo/webhook/vip-priority).
func TestHandler_IssueLabelsChanged_VIPRemovedTakesEffectNextScheduling(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	vip := vipIssue(7, "open")
	vip.UpdatedAt = testUpdatedAt.Add(time.Minute)
	plain := testIssue(7, "open")
	plain.UpdatedAt = testUpdatedAt.Add(2 * time.Minute)

	api.issues[7] = vip
	serve(t, h, signedRequest(t, "s3cret", "issue_label", "label_updated", issuePayload("o/r", 7, "label_updated")))
	api.issues[7] = plain
	serve(t, h, signedRequest(t, "s3cret", "issue_label", "label_updated", issuePayload("o/r", 7, "label_updated")))
	api.issues[7] = vip
	serve(t, h, signedRequest(t, "s3cret", "issue_label", "label_updated", issuePayload("o/r", 7, "label_updated")))

	tasks := q.all()
	if len(tasks) != 3 {
		t.Fatalf("got %d tasks, want 3", len(tasks))
	}
	want := []string{PriorityTeacher, "", PriorityTeacher}
	for i, w := range want {
		if tasks[i].Priority != w {
			t.Errorf("task %d priority = %q, want %q", i, tasks[i].Priority, w)
		}
	}
}

// TestHandler_IssueClosed_CascadeVIPMemberDispatchesAtTeacher: the
// unblock cascade dispatches through the same pipeline, so a vip member
// woken by a close is scheduled at teacher too — by its own label, and
// by the label on the tracker gating its forest, which the leg reads
// because the cascade carries keys rather than blocker rows
// (§forgejo/webhook/vip-priority, §forgejo/decisions/unblock-cascade).
func TestHandler_IssueClosed_CascadeVIPMemberDispatchesAtTeacher(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeAPI)
		want  string
	}{
		{
			name:  "the member carries no label",
			setup: func(*fakeAPI) {},
			want:  "",
		},
		{
			name: "the member carries vip",
			setup: func(api *fakeAPI) {
				api.issues[10].Labels = append(api.issues[10].Labels, LabelVIP)
			},
			want: PriorityTeacher,
		},
		{
			// The woken member wears nothing; the tracker gating its
			// forest wears the label, read from the blocker rows the leg
			// fetches for it (§forgejo/webhook/vip-priority).
			name: "the tracker gating the member carries vip",
			setup: func(api *fakeAPI) {
				api.deps[10] = []Issue{vipTrackerIssue(5, "closed", true), vipRootIssue(2, "closed"), *testIssue(7, "closed")}
				api.deps[5] = []Issue{vipRootIssue(2, "closed")}
			},
			want: PriorityTeacher,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, _ := newTestEngine(t)
			h := NewHandler(eng, "s3cret", nil)
			api.issues[7] = testIssue(7, "closed")
			api.issues[10] = testIssue(10, "open")
			api.blocks[7] = []Issue{*testIssue(10, "open")}
			api.deps[10] = []Issue{*testIssue(7, "closed")}
			tc.setup(api)

			rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", rec.Code)
			}
			tasks := q.all()
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1 (implement for issue 10)", len(tasks))
			}
			if tasks[0].Priority != tc.want {
				t.Errorf("priority = %q, want %q", tasks[0].Priority, tc.want)
			}
		})
	}
}

// TestHandler_IssueEdited_DurableStampBoundsTheReFireAcrossARestart: the
// watermark no longer suppresses these rows, so what spaces their
// re-fire must outlive the process — otherwise every restart, and with
// it every crash-loop, admits one agent task per tracked key per
// still-ready action with no interval spent. The fire instant the
// dispatch records beside the digest is what the bound reads when the
// new process holds no stamp of its own
// (§forgejo/decisions/loop-prevention, §forgejo/state/watermark).
func TestHandler_IssueEdited_DurableStampBoundsTheReFireAcrossARestart(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.issues[7] = &Issue{Number: 7, State: "open", Repository: "o/r", UpdatedAt: testUpdatedAt}
	key := Key{Repo: "o/r", Kind: KindIssue, Number: 7}
	ev := Event{Type: EventIssueEdited, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"}

	eng.HandleEvent(ev)
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the edited issue to dispatch once", len(tasks))
	}
	w, err := store.Load(key)
	if err != nil || w == nil || w.FiredAt == nil {
		t.Fatalf("watermark = %+v, %v, want the dispatch to stamp when it fired", w, err)
	}

	// A restart: a fresh engine over the same store, holding no stamp.
	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.HandleEvent(ev)
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks after the restart, want the durable stamp to hold the re-fire back; all = %+v", len(tasks), tasks)
	}

	// The instant the store records is a clock, not a latch: once the
	// interval has passed the same state re-fires again.
	aged := time.Now().Add(-eng.cfg.ReconcileInterval - time.Minute)
	w.FiredAt = &aged
	if err := store.Save(key, *w); err != nil {
		t.Fatalf("Save: %v", err)
	}
	restarted.HandleEvent(ev)
	if tasks := q.all(); len(tasks) != 2 {
		t.Fatalf("got %d tasks with the interval spent, want 2; all = %+v", len(tasks), tasks)
	}
}

// TestHandler_IssueEdited_FutureStampedInstantCountsAsSpent: the durable
// instant is a wall clock — the monotonic reading does not survive the store —
// so it can read as an instant that has not arrived yet: the clock corrected
// backwards at boot, or a store restored from a host whose clock ran ahead.
// Read as unspent it would hold every state-governed row on the key off until
// the clock caught up, restarts included. The bound spaces a re-fire and never
// silences a row, so a stamp dated ahead of the clock is an expired one
// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention,
// s-git/maitred#259).
func TestHandler_IssueEdited_FutureStampedInstantCountsAsSpent(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.issues[7] = &Issue{Number: 7, State: "open", Repository: "o/r", UpdatedAt: testUpdatedAt}
	key := Key{Repo: "o/r", Kind: KindIssue, Number: 7}
	ev := Event{Type: EventIssueEdited, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"}

	eng.HandleEvent(ev)
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the edited issue to dispatch once", len(tasks))
	}
	w, err := store.Load(key)
	if err != nil || w == nil || w.FiredAt == nil {
		t.Fatalf("watermark = %+v, %v, want the dispatch to stamp when it fired", w, err)
	}
	ahead := time.Now().Add(eng.cfg.ReconcileInterval + time.Hour)
	w.FiredAt = &ahead
	if err := store.Save(key, *w); err != nil {
		t.Fatalf("Save: %v", err)
	}

	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.HandleEvent(ev)
	if tasks := q.all(); len(tasks) != 2 {
		t.Fatalf("got %d tasks with the stamp dated ahead of the clock, want it read as spent and the row dispatched; all = %+v", len(tasks), tasks)
	}
}

// TestHandler_PRFanOut_KeepsTheDurableStampForARestart: the review fan-out is
// the other writer of a key's main slot, so the fire instant that paces a
// re-fire must ride that write as it rides a singleton's. A fan-out that kept
// the (action, digest) pair and dropped the instant would leave the store
// looking recorded with nothing in it to pace on, and the first sweep after a
// restart would re-fire a pull-request row whose inputs have not moved: the
// digest says dispatch and only the fire instant in the main slot holds it back
// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention,
// s-git/maitred#260).
func TestHandler_PRFanOut_KeepsTheDurableStampForARestart(t *testing.T) {
	lenses := []ReviewLens{
		{Identity: "lens-a", Prompt: "/pr-review-a {{.PRURL}}", Timeout: 30 * time.Minute},
		{Identity: "lens-b", Prompt: "/pr-review-b {{.PRURL}}", Timeout: 30 * time.Minute},
	}
	eng, api, q, store := newTestEngine(t)
	eng.cfg.Reviews = lenses
	api.pulls[9] = testPR(9, "open", false)
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	// The PR is behind: rebase lands in the main slot and stamps the instant
	// beside the head it dispatched at.
	eng.HandleEvent(Event{Type: EventPRSynced, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks, want rebase dispatched once; all = %+v", len(tasks), tasks)
	}
	w, err := store.Load(key)
	wantDigest := digestFor(ActionRebase, Event{Kind: KindPR}, State{PR: api.pulls[9]})
	if err != nil || w == nil || w.Action != string(ActionRebase) || w.Revision != wantDigest || w.FiredAt == nil {
		t.Fatalf("watermark = %+v, %v, want rebase at the digest it derives (%s) with its fire instant", w, err, wantDigest)
	}
	fired := *w.FiredAt

	// The forge re-reads mergeability, and the next sweep finds both lenses
	// still owed a review at this head: the fan-out dispatches, and its write
	// is the main slot's last writer.
	api.pulls[9].Mergeable = true
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 3 {
		t.Fatalf("got %d tasks, want one review task per lens; all = %+v", len(tasks), tasks)
	}
	w, err = store.Load(key)
	if err != nil || w == nil {
		t.Fatalf("Load = %+v, %v, want the fan-out's watermark", w, err)
	}
	if w.Action != string(ActionRebase) || w.Revision != wantDigest {
		t.Fatalf("main slot = %s @ %s, want the fan-out to keep the dispatch it found there", w.Action, w.Revision)
	}
	if w.FiredAt == nil || !w.FiredAt.Equal(fired) {
		t.Fatalf("fire instant = %v, want the fan-out's write to carry the instant the dispatch stamped (%v)", w.FiredAt, fired)
	}
	for _, lens := range lenses {
		if _, ok := w.Subjects[lens.Identity]; !ok {
			t.Fatalf("subject slots = %+v, want a slot per dispatched lens", w.Subjects)
		}
	}

	// A restart — a fresh engine over the same store, holding no stamp of its
	// own — and mergeability retracted, so the rebase row arrives at the digest
	// it already dispatched at and asks the bound. What holds the re-fire back
	// is the instant in the slot the fan-out wrote last.
	api.pulls[9].Mergeable = false
	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.cfg.Reviews = lenses
	restarted.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 3 {
		t.Fatalf("got %d tasks on the sweep after the restart, want the durable stamp to hold the re-fire back; all = %+v", len(tasks), tasks)
	}
}

// TestReconcile_PRSlotWithoutAFireInstantRefiresOnceAndIsRestamped: the slot an
// earlier release left behind for a pull-request row names the action and the
// head it dispatched at and carries no fire instant, because that stamp did not
// exist when the slot was written. The head has not moved, so the pair the
// bound matches is the pair the slot holds and there is no instant beside it to
// pace on: the deploy's first sweep re-fires the row, and that dispatch's write
// carries the instant, so the missing stamp costs one re-fire and no more
// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention).
func TestReconcile_PRSlotWithoutAFireInstantRefiresOnceAndIsRestamped(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.pulls[9] = testPR(9, "open", false) // an unmoved head the rebase row reads
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}
	// The slot records the digest the row derives over that unchanged
	// state, so the only thing missing from it is the fire instant.
	if err := store.Save(key, Watermark{Action: string(ActionRebase), Revision: digestFor(ActionRebase, Event{Kind: KindPR}, State{PR: api.pulls[9]})}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// No dispatch of this process's own, so memory holds no stamp and the
	// bound reads the slot the store holds.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks on the first sweep over that slot, want the row a slot cannot pace to dispatch; all = %+v", len(tasks), tasks)
	}
	w, err := store.Load(key)
	if err != nil || w == nil || w.Action != string(ActionRebase) || !slotIsDigest(w.Revision) || w.FiredAt == nil {
		t.Fatalf("watermark = %+v, %v, want the dispatch to rewrite the slot with an instant", w, err)
	}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks at the same head inside one interval, want the instant the row wrote to pace the re-fire; all = %+v", len(tasks), tasks)
	}
}

// TestDispatchCascade_LostBlockerReadHoldsTheLegBack: the read the
// cascade's issue leg pays is a declared input of the digest that decides
// the leg, so a lost read holds the leg back rather than dispatching at —
// and recording — a digest folded over a state missing that input. The
// sweep is the backstop for the member the cascade woke
// (§forgejo/webhook/vip-priority, §forgejo/reconciliation/the-sweep,
// §forgejo/decisions/inputs).
func TestDispatchCascade_LostBlockerReadHoldsTheLegBack(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	api.issues[10] = testIssue(10, "open")
	api.depsErr = errors.New("dependencies unavailable")

	key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
	cd := CascadeDispatch{Key: key, Action: ActionImplement}
	if _, err := eng.dispatchCascade(cd, "alice"); err == nil {
		t.Error("dispatchCascade succeeded, want the lost declared read to hold the leg back")
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Errorf("got %d tasks, want none; all = %+v", len(tasks), tasks)
	}
	// A digest no other path derives must not enter the store either —
	// the sweep would read it as a state the engine had reacted to,
	// dispatch again at the real one, and spend two agent runs on one
	// unblocking.
	w, err := store.Load(key)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w != nil {
		t.Errorf("watermark = %+v, want the leg to leave the store as it found it", w)
	}
}

// TestDispatchCascade_IssueLegRecordsTheRefetchedDigest: one state, one
// digest. The cascade's issue leg carries keys rather than state, so the
// digest it records must be the one the re-fetch's state shape yields, or
// the same unblocking would read as unseen state on the next sweep
// (§forgejo/webhook/re-fetch, §forgejo/decisions/inputs, s-git/maitred#259).
// The blocker lives in another repository on purpose: the blocker fold
// states it as o/other#3, so a leg that never read the rows folds a digest
// this assertion cannot match. No pull request auto-closes the issue, so
// the delivery relation states its one fact — no delivery — on both paths.
func TestDispatchCascade_IssueLegRecordsTheRefetchedDigest(t *testing.T) {
	eng, api, _, store := newTestEngine(t)
	api.issues[10] = testIssue(10, "open")
	blocker := Issue{Number: 3, State: "open", Repository: "o/other"}
	api.deps[10] = []Issue{blocker}

	key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
	cd := CascadeDispatch{Key: key, Action: ActionImplement}
	if _, err := eng.dispatchCascade(cd, "alice"); err != nil {
		t.Fatalf("dispatchCascade: %v", err)
	}
	w, err := store.Load(key)
	if err != nil || w == nil {
		t.Fatalf("Load = %+v, %v, want the leg's watermark", w, err)
	}
	want := digestFor(ActionImplement, Event{}, State{
		Issue:    api.issues[10],
		Blockers: api.deps[10],
	})
	if w.Revision != want {
		t.Errorf("watermark revision = %q, want the re-fetch's digest %q", w.Revision, want)
	}
}

// TestHandleEvent_DecomposeDigestGate_ArmsOnTheEventPath: the event
// path's decompose row consults the same gate the sweep assembled —
// here, an edit at a fresh revision whose digest is unchanged dispatches
// nothing, and the forest slot the sweep refreshed is what the gate read
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209).
func TestHandleEvent_DecomposeDigestGate_ArmsOnTheEventPath(t *testing.T) {
	eng, api, q, _ := quietForest(t)
	eng.Reconcile()
	quiet := len(q.all())
	if quiet != 1 {
		t.Fatalf("first sweep dispatched %d tasks, want the one first-observation decompose", quiet)
	}

	// An edit at a new revision that moves no folded fact: the gate
	// answers before the watermark can.
	api.mu.Lock()
	api.issues[1].UpdatedAt = testUpdatedAt.Add(time.Hour)
	api.mu.Unlock()
	eng.HandleEvent(Event{Type: EventIssueEdited, Repo: "o/r", Kind: KindIssue, Number: 1, Sender: "alice"})
	if got := len(q.all()); got != quiet {
		t.Fatalf("dispatched %d tasks after an edit that moved nothing, want silence", got)
	}
}

// TestHandleEvent_TrackerCommentAsksTheGate: a comment on a commissioned
// forest's tracker asks that forest's digest gate on the event path, so a
// person answering the decomposer on the carrier where the forest reports
// is considered on arrival rather than one reconcile interval later. The
// first such observation commissions the run and refreshes the forest's
// slot; the same thread again at an unchanged digest dispatches nothing —
// the gate, not the watermark, is what paces this row on both paths. A
// comment on a member of that forest is deliberately the noisier path's
// own: `reassess` alone, and not one read of the forest paid for
// (§forgejo/decisions/transition-table, §forgejo/decisions/actionable-state-digest,
// §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
// s-git/maitred#280).
func TestHandleEvent_TrackerCommentAsksTheGate(t *testing.T) {
	eng, api, q, store := quietForest(t)
	api.mu.Lock()
	api.issues[1].State = "closed" // the commissioning gesture
	api.deps[2] = []Issue{*api.issues[1], *api.issues[4]}
	member := &Issue{Number: 5, State: "open", UpdatedAt: testUpdatedAt, Repository: "o/r"}
	api.issues[5] = member
	api.deps[5] = []Issue{*api.issues[1]}
	api.mu.Unlock()

	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "alice"})
	tasks := q.all()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the one decompose a comment on the tracker's forest earns", tasks)
	}
	slot, err := store.Load(ForestKey("o/r", 1))
	if err != nil {
		t.Fatalf("load forest slot: %v", err)
	}
	if slot == nil || slot.Digest == "" {
		t.Fatalf("forest slot = %+v, want the observation the dispatch refreshed", slot)
	}

	// Nothing else in the forest moved, so the gate answers for the
	// second arrival as the sweep's row would: unchanged, and silent.
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "alice"})
	if got := len(q.all()); got != 1 {
		t.Fatalf("dispatched %d tasks at an unchanged digest, want the gate to hold the second run back", got)
	}

	// A comment that does move the digest arrives inside the forest's
	// interval: every counted comment is a new digest, so it is the
	// forest's own bound, not the (action, digest) pair's, that spaces
	// this row — a thread's arrival rate is not what commissions runs.
	// Nothing is lost but latency: the run the bound permits re-reads
	// every comment the spaced ones folded
	// (§forgejo/decisions/loop-prevention, s-git/maitred#280).
	api.mu.Lock()
	api.comments[2] = append(api.comments[2], Comment{Author: "alice", Body: "a second comment"})
	api.mu.Unlock()
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "alice"})
	if got := len(q.all()); got != 1 {
		t.Fatalf("dispatched %d tasks at a moved digest inside the forest's interval, want the forest bound to space the run", got)
	}

	// The bound's interval spent, the same row asks again.
	eng.stampReFireAt(ForestKey("o/r", 1), ActionDecompose, "", "a-landed-digest", time.Now().Add(-2*eng.cfg.ReconcileInterval))
	api.mu.Lock()
	api.comments[2] = append(api.comments[2], Comment{Author: "bob", Body: "a later comment"})
	api.mu.Unlock()
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "bob"})
	tasks = q.all()
	if len(tasks) != 2 || !strings.Contains(tasks[1].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the forest's comment row to ask again once the bound's interval is spent", tasks)
	}

	// The member's thread is the contrast: `reassess` alone, and the
	// forest is read no further than the tracker's row already read it
	// (s-git/maitred#280).
	readBefore := api.callCount("GetIssue:o/r/1")
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 5, Sender: "alice"})
	tasks = q.all()
	if len(tasks) != 3 || !strings.Contains(tasks[2].Prompt, "action=reassess") {
		t.Fatalf("got %+v, want the member's comment to dispatch reassess alone", tasks)
	}
	if got := api.callCount("GetIssue:o/r/1"); got != readBefore {
		t.Errorf("the member's comment read the forest's root %d times, want no forest read on that path at all", got-readBefore)
	}
}

// TestHandleEvent_TrackerCommentUnderAStandingRootAsksTheGate: the tracker
// is a forest's carrier whatever the standing of the root that gates it, so
// the operator's words on the object that carries the reports ask the same
// gate the root's row asks rather than waiting one reconcile interval for
// the sweep to notice them. The dispatch names the component of the forest's
// actionable state that moved, and the log records no hold-off pointing at
// the root's row (§forgejo/decisions/transition-table,
// §forgejo/observability/the-decision-log, s-git/maitred#319).
func TestHandleEvent_TrackerCommentUnderAStandingRootAsksTheGate(t *testing.T) {
	eng, api, q, store := quietForest(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))

	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "alice"})
	tasks := q.all()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the one decompose a comment on a tracker under a standing root earns", tasks)
	}
	if reason := lastReasonFor(t, &log, "o/r/issue/2"); strings.Contains(reason, "its own row carries the curation") {
		t.Errorf("decision reason %q, want no hold-off naming the root's row", reason)
	}
	slot, err := store.Load(ForestKey("o/r", 1))
	if err != nil {
		t.Fatalf("load forest slot: %v", err)
	}
	if slot == nil || slot.Digest == "" {
		t.Fatalf("forest slot = %+v, want the observation the dispatch refreshed", slot)
	}

	// A later comment on the same carrier, the forest's bound spent, asks
	// the gate again and names the component that moved: the standing root
	// changed which sentence the row speaks, not what it reads.
	eng.stampReFireAt(ForestKey("o/r", 1), ActionDecompose, "", "a-landed-digest", time.Now().Add(-2*eng.cfg.ReconcileInterval))
	api.mu.Lock()
	api.comments[2] = append(api.comments[2], Comment{Author: "bob", Body: "and one more thing"})
	api.mu.Unlock()
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "bob"})
	tasks = q.all()
	if len(tasks) != 2 || !strings.Contains(tasks[1].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the tracker's comment row to ask again once the forest's interval is spent", tasks)
	}
	if reason := lastReasonFor(t, &log, "o/r/issue/2"); !strings.Contains(reason, "a comment authored outside the engine") {
		t.Errorf("decision reason %q, want it to name the component of the forest's state that moved", reason)
	}
}

// TestHandleEvent_ForestBoundPacesBothCarriers: one forest gets one answer,
// which is also one forest getting one dispatch. The per-forest bound the
// tracker's comment row keeps is the forest's, not that carrier's, so a
// comment on either carrier inside one reconcile interval arrives at a stamp
// the other carrier's run already left — whichever carrier landed first did
// the curing (§forgejo/decisions/loop-prevention, s-git/maitred#319).
func TestHandleEvent_ForestBoundPacesBothCarriers(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, next int
	}{
		{"a root's comment spaces its tracker's", 1, 2},
		{"a tracker's comment spaces its root's", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, store := quietForest(t)

			eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: tc.first, Sender: "alice"})
			tasks := q.all()
			if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action=decompose") {
				t.Fatalf("got %+v, want the one decompose the first carrier's comment earns", tasks)
			}
			slot, err := store.Load(ForestKey("o/r", 1))
			if err != nil {
				t.Fatalf("load forest slot: %v", err)
			}
			if slot == nil || slot.Digest == "" {
				t.Fatalf("forest slot = %+v, want the observation the dispatch refreshed", slot)
			}

			// The other carrier's comment moves the forest's digest, so the
			// gate would dispatch it: the forest's own stamp is what spaces
			// it, and the sweep is what collects the fact later.
			api.mu.Lock()
			api.comments[tc.next] = append(api.comments[tc.next], Comment{Author: "bob", Body: "a word on the other carrier"})
			api.mu.Unlock()
			eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: tc.next, Sender: "bob"})
			if got := len(q.all()); got != 1 {
				t.Fatalf("dispatched %d tasks for one forest inside one interval, want the carriers to share the bound", got)
			}
		})
	}
}

// TestHandleEvent_VerdictReFireSharesTheForestBound: a rejected forest at
// rest is re-curated once per interval, not once per row asking it. The
// sweep's verdict leg dispatches at a digest the row cannot move, so the
// (action, revision) bound spaces nothing there — a carrier comment's run,
// landed at its own digest, leaves that pair unspent. The forest's own
// stamp is what keeps the sweep's re-fire inside the interval the
// comment's run already bought, and the sweep stays what recovers once
// it's spent (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
// s-git/maitred#302, s-git/maitred#319).
func TestHandleEvent_VerdictReFireSharesTheForestBound(t *testing.T) {
	eng, api, q, _ := quietForest(t)
	var log bytes.Buffer
	eng.log = slog.New(slog.NewJSONHandler(&log, nil))
	api.mu.Lock()
	api.issues[2].Labels = []string{LabelOutcome, LabelUnapprovedForest}
	api.blocks[1] = []Issue{*api.issues[2], *api.issues[4]}
	api.mu.Unlock()

	// A carrier's comment lands a curation run and stamps the forest.
	eng.HandleEvent(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 2, Sender: "alice"})
	tasks := q.all()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the one decompose the carrier's comment earns", tasks)
	}

	// The next sweep's verdict re-fire asks the row at the digest the
	// row cannot move: the forest's stamp, not the object's pair, is
	// what spaces it — one forest, one run per interval.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 1, Sender: "maitred"})
	if got := len(q.all()); got != 1 {
		t.Fatalf("dispatched %d tasks for one rejected forest inside one interval, want the verdict's re-fire spaced by the forest bound", got)
	}
	if reason := lastReasonFor(t, &log, "o/r/issue/1"); !strings.Contains(reason, "forest o/r#1 re-fired") {
		t.Errorf("decision reason %q, want the hold-off to name the forest bound", reason)
	}

	// The forest's interval spent, the same verdict leg asks again: the
	// bound is a rate, and a rejected forest stays curated every
	// interval until the verdict clears.
	eng.stampReFireAt(ForestKey("o/r", 1), ActionDecompose, "", "a-landed-digest", time.Now().Add(-2*eng.cfg.ReconcileInterval))
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 1, Sender: "maitred"})
	tasks = q.all()
	if len(tasks) != 2 || !strings.Contains(tasks[1].Prompt, "action=decompose") {
		t.Fatalf("got %+v, want the verdict leg to ask again once the forest's interval is spent", tasks)
	}
}

// TestReconcile_MergeRowAtAFrozenHeadRefiresAtTheNextSweep: a merge run
// that died leaves the state that asked for it untouched — every lens
// still approving, the head unchanged because nothing merged — so the
// sweep that follows arrives at the digest the watermark already records.
// The row dispatches there and the re-fire bound spaces it: one attempt
// per reconcile interval, and a merge the forge never ran is retried on
// the next sweep rather than waiting for a push that cannot come
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/loop-prevention, s-git/maitred#260).
func TestReconcile_MergeRowAtAFrozenHeadRefiresAtTheNextSweep(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.Reviews = []ReviewLens{{Identity: "bob", Prompt: "/pr-review {{.PRURL}}", Timeout: 30 * time.Minute}}
	api.pulls[9] = testPR(9, "open", true)
	api.pulls[9].Body = "Delivers issue 7.\n\nFixes #7"
	api.reviews[9] = []Review{{Author: "bob", Event: ReviewApproved, CommitID: "sha-9"}}
	api.blocks[9] = []Issue{*testIssue(7, "open")}
	opted := testIssue(7, "open")
	opted.Labels = []string{LabelAgenticAutoMerge}
	api.issues[7] = opted
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	// The first sweep asks for the merge and records the digest it
	// dispatched at beside the instant.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	tasks := q.all()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Prompt, "action="+string(ActionMergeOrWait)) {
		t.Fatalf("got %+v, want the one merge-or-wait dispatch", tasks)
	}
	w, err := store.Load(key)
	if err != nil || w == nil || w.Action != string(ActionMergeOrWait) || w.FiredAt == nil {
		t.Fatalf("watermark = %+v, %v, want merge-or-wait with its fire instant", w, err)
	}

	// The merge run died: the forge moved nothing, so the next sweep
	// inside the interval finds the same digest and the bound holds the
	// second attempt back.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 1 {
		t.Fatalf("got %d tasks inside one interval, want the bound to hold the re-fire back; all = %+v", len(tasks), tasks)
	}

	// One interval later the same unchanged digest asks again — the row a
	// dead run left behind is retried, not left waiting for a push. The
	// interval is read from the instant the slot holds, which is what a
	// restart sees when it holds no stamp of its own
	// (§forgejo/decisions/loop-prevention).
	stamped := *w
	fired := stamped.FiredAt.Add(-eng.cfg.ReconcileInterval - time.Second)
	stamped.FiredAt = &fired
	if err := store.Save(key, stamped); err != nil {
		t.Fatalf("Save: %v", err)
	}
	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.cfg.Reviews = eng.cfg.Reviews
	restarted.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all(); len(tasks) != 2 || !strings.Contains(tasks[1].Prompt, "action="+string(ActionMergeOrWait)) {
		t.Fatalf("got %+v, want the merge row re-fired one interval on", q.all())
	}
}

// TestReconcile_FanOutRefiresOnlyTheLensThatNeverReported: the sweep's
// fan-out is owed by standing, not by the digest it recorded — a lens
// whose report landed at head is done whatever else moves on the PR, and
// one whose never did is re-fired however little else moved. A sibling's
// report therefore does not re-ask a lens that already reported, and a
// lens whose identity no review on the PR carries is re-asked every
// sweep at the bound's pace — including across a restart, where it is
// the durable instant in the lens's own slot that keeps the bound's
// pace (§forgejo/decisions/review-lenses,
// §forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/state/watermark, s-git/maitred#260).
func TestReconcile_FanOutRefiresOnlyTheLensThatNeverReported(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.Reviews = []ReviewLens{
		{Identity: "lens-a", Prompt: "/pr-review-a {{.PRURL}}", Timeout: 30 * time.Minute},
		{Identity: "lens-b", Prompt: "/pr-review-b {{.PRURL}}", Timeout: 30 * time.Minute},
	}
	api.pulls[9] = testPR(9, "open", true)
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	// The fan-out that opened the PR dispatched both lenses and recorded
	// one slot each — the shape a dispatch leaves behind.
	eng.HandleEvent(Event{Type: EventPROpened, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"})
	w, err := store.Load(key)
	if err != nil || w == nil || len(w.Subjects) != 2 {
		t.Fatalf("watermark = %+v, %v, want a slot per lens", w, err)
	}

	// lens-a reports at head; lens-b never does. The report moves
	// lens-a's digest, not the slots: the fan-out's two slots stand as
	// the dispatch left them.
	api.reviews[9] = []Review{{Author: "lens-a", Event: ReviewApproved, CommitID: "sha-9"}}

	// lens-a's report arrives. The sweep that follows owes only lens-b,
	// even though the digest lens-b was dispatched at has not moved.
	serve(t, NewHandler(eng, "s3cret", nil), signedRequest(t, "s3cret", "pull_request_review_submitted", "", prPayload("o/r", 9, "submitted")))

	// A restart inside the interval — a fresh engine over the store the
	// fan-out wrote, with no stamp of its own to read — buys no re-fire
	// the interval has not paid for: lens-b is still owed, but its
	// slot's fire instant is unspent, and the durable instant in the
	// subject's own slot is what spaces it
	// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention).
	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.cfg.Reviews = eng.cfg.Reviews
	before := len(q.all())
	restarted.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	if tasks := q.all()[before:]; len(tasks) != 0 {
		t.Fatalf("got %d tasks on the first sweep after a restart inside the interval, want the owed lens spaced by its slot's durable instant; all = %+v", len(tasks), tasks)
	}

	// One interval on: the sweep asks the lens that never reported and
	// no other.
	w, err = store.Load(key)
	if err != nil || w == nil {
		t.Fatalf("Load: %v", err)
	}
	aged := map[string]Slot{}
	for subject, slot := range w.Subjects {
		fired := slot.FiredAt.Add(-eng.cfg.ReconcileInterval - time.Second)
		slot.FiredAt = &fired
		aged[subject] = slot
	}
	w.Subjects = aged
	if err := store.Save(key, *w); err != nil {
		t.Fatalf("Save: %v", err)
	}
	before = len(q.all())
	restarted.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})
	tasks := q.all()[before:]
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the one review the lens still owes; all = %+v", len(tasks), tasks)
	}
	for _, task := range tasks {
		if strings.Contains(task.DedupKey, "review-lens-a-") {
			t.Errorf("task %q re-asked the lens that already reported at head", task.DedupKey)
		}
		if !strings.Contains(task.DedupKey, "review-lens-b-") {
			t.Errorf("task %q = %q, want the lens that never reported", task.DedupKey, task.DedupKey)
		}
	}
	// The write keeps the lens that reported: its slot records its own
	// standing, and the fan-out dispatching a subset rewrites only the
	// lenses it dispatched (§forgejo/state/watermark).
	after, err := store.Load(key)
	if err != nil || after == nil {
		t.Fatalf("Load: %v", err)
	}
	for _, lens := range []string{"lens-a", "lens-b"} {
		if after.Subjects[lens].Action != string(ActionReview) {
			t.Errorf("subject slot %q = %+v, want its review standing kept", lens, after.Subjects[lens])
		}
	}
}

// TestReconcile_FanOutMixedSpacingKeepsTheOwedLens: the bound paces a
// lens, never the fan-out. Where two owed lenses fall out of step — one
// whose interval is spent, one whose durable fire instant is not — the
// lens the state still owes is dispatched and only the other is named as
// spaced. Spacing the whole fan-out whenever any one lens is spaced would
// leave every other test green while holding an owed lens silent for an
// interval, which is the failure mode s-git/maitred#260 exists to rule
// out (§forgejo/decisions/review-lenses,
// §forgejo/reconciliation/the-state-is-the-watermark).
func TestReconcile_FanOutMixedSpacingKeepsTheOwedLens(t *testing.T) {
	var log bytes.Buffer
	eng, api, q, store := newTestEngine(t)
	eng.cfg.Reviews = []ReviewLens{
		{Identity: "lens-a", Prompt: "/pr-review-a {{.PRURL}}", Timeout: 30 * time.Minute},
		{Identity: "lens-b", Prompt: "/pr-review-b {{.PRURL}}", Timeout: 30 * time.Minute},
	}
	api.pulls[9] = testPR(9, "open", true)
	key := Key{Repo: "o/r", Kind: KindPR, Number: 9}

	// Neither lens has reported, so the sweep owes both and the bound
	// decides each by its own stamp alone.
	eng.HandleEvent(Event{Type: EventPROpened, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "alice"})
	w, err := store.Load(key)
	if err != nil || w == nil || len(w.Subjects) != 2 {
		t.Fatalf("watermark = %+v, %v, want a slot per lens", w, err)
	}

	// lens-a's interval is spent and lens-b's is not — the shape two
	// lenses out of step leave behind. A restart stands between the two
	// sweeps so the durable instants are what answer.
	aged := map[string]Slot{}
	for subject, slot := range w.Subjects {
		if subject == "lens-a" {
			fired := slot.FiredAt.Add(-eng.cfg.ReconcileInterval - time.Second)
			slot.FiredAt = &fired
		}
		aged[subject] = slot
	}
	w.Subjects = aged
	if err := store.Save(key, *w); err != nil {
		t.Fatalf("Save: %v", err)
	}
	restarted := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.log = slog.New(slog.NewJSONHandler(&log, nil))
	restarted.cfg.Reviews = eng.cfg.Reviews
	before := len(q.all())

	restarted.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindPR, Number: 9, Sender: "maitred"})

	tasks := q.all()[before:]
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the owed lens dispatched beside a spaced sibling; all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].DedupKey, "review-lens-a-") {
		t.Errorf("task %q = %q, want the lens whose interval is spent", tasks[0].DedupKey, tasks[0].DedupKey)
	}
	if reason := lastReasonFor(t, &log, "o/r/pr/9"); !strings.Contains(reason, "the re-fire bound spaced lens-b") {
		t.Errorf("decision reason %q does not name the lens the bound spaced", reason)
	}
}

// TestHandler_FailedReadHoldsOffNamingTheInput pins that a read the
// engine could not pay for reaches the decision log as a hold-off
// naming which input could not be proven, rather than as silence: an
// unread input is never the input being satisfied, the row that needed
// it stamps no watermark, and the reconciliation sweep asks again
// (§forgejo/webhook/the-pipeline, §forgejo/webhook/re-fetch,
// §forgejo/decisions/inputs, s-git/maitred#261).
func TestHandler_FailedReadHoldsOffNamingTheInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		event  func(t *testing.T, h *Handler)
		reads  string
		break_ func(*fakeAPI)
		key    Key
	}{
		{
			name: "the object itself went unread",
			event: func(t *testing.T, h *Handler) {
				serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
			},
			reads:  "GetIssue:r/7",
			break_: func(api *fakeAPI) { api.getIssueErrOn = map[int]error{7: errors.New("issue endpoint down")} },
			key:    Key{Repo: "o/r", Kind: KindIssue, Number: 7},
		},
		{
			name: "the dependency listing went unread",
			event: func(t *testing.T, h *Handler) {
				serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
			},
			reads:  "IssueDependencies:r/7",
			break_: func(api *fakeAPI) { api.depsErr = errors.New("dependencies endpoint down") },
			key:    Key{Repo: "o/r", Kind: KindIssue, Number: 7},
		},
		{
			name: "the review listing went unread",
			event: func(t *testing.T, h *Handler) {
				serve(t, h, signedRequest(t, "s3cret", "pull_request_sync", "synchronized", prPayload("o/r", 9, "synchronized")))
			},
			reads:  "ListPullRequestReviews:r/9",
			break_: func(api *fakeAPI) { api.reviewsErr = errors.New("reviews endpoint down") },
			key:    Key{Repo: "o/r", Kind: KindPR, Number: 9},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, api, q, store := newTestEngine(t)
			h := NewHandler(eng, "s3cret", nil)
			api.issues[7] = testIssue(7, "open")
			api.pulls[9] = &PullRequest{Number: 9, State: "open", Mergeable: true, HeadSHA: "abc"}
			tc.break_(api)

			tc.event(t, h)
			if n := api.callCount(tc.reads); n == 0 {
				t.Fatalf("the read this case breaks (%s) was never reached", tc.reads)
			}
			if tasks := q.all(); len(tasks) != 0 {
				t.Errorf("dispatched %d tasks over an input that could not be proven: %+v", len(tasks), tasks)
			}
			w, err := store.Load(tc.key)
			if err != nil || w != nil {
				t.Errorf("watermark recorded over an unread input: %v, %v", w, err)
			}
			reason := decisionReason(eng, tc.key)
			if !strings.Contains(reason, "could not be proven") {
				t.Errorf("decision log reason %q does not say which input could not be proven", reason)
			}
		})
	}

	t.Run("a repository whose scope is unknown says so", func(t *testing.T) {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		api.listReposErr = errors.New("repository listing down")
		serve(t, h, signedRequest(t, "s3cret", "issues", "opened", issuePayload("o/r", 7, "opened")))
		if tasks := q.all(); len(tasks) != 0 {
			t.Errorf("dispatched %d tasks with the scope unknown: %+v", len(tasks), tasks)
		}
		reason := decisionReason(eng, Key{Repo: "o/r", Kind: KindIssue, Number: 7})
		if !strings.Contains(reason, "could not be proven") || !strings.Contains(reason, "repository listing down") {
			t.Errorf("decision log reason %q reads as a deliberate exclusion, not as a failed read", reason)
		}
	})
}

// decisionReason is the reason the decision log holds for one key, the
// reader's view of the hold-off a failed read left
// (§forgejo/observability/the-decision-log).
func decisionReason(eng *Engine, k Key) string {
	for _, tr := range eng.Tracked() {
		if tr.Key == k {
			return tr.Decision.Reason
		}
	}
	return ""
}

// TestHandler_BurstOfClosesDispatchesOncePerReadyObject: a burst is a storm of
// closes. Five members of one forest closing at once is five deliveries whose
// reached sets overlap heavily — each of them reads the same graph and names the
// same newly ready member — and the overlap is absorbed by the watermark and the
// dispatch's dedup key, which is why nothing about the queue's configuration
// gained a bound (§forgejo/decisions/unblock-cascade,
// §forgejo/webhook/the-pipeline, s-git/maitred#256).
func TestHandler_BurstOfClosesDispatchesOncePerReadyObject(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// The member five siblings gate, and the five siblings as the forge
	// shows them once the burst has landed: every delivery that arrives sees
	// all five closed, which is what makes this a burst and not a sequence.
	member := testIssue(20, "open")
	api.issues[20] = member
	var gates []Issue
	for n := 7; n < 7+5; n++ {
		gate := testIssue(n, "closed")
		api.issues[n] = gate
		api.blocks[n] = []Issue{*member}
		gates = append(gates, *gate)
	}
	api.deps[20] = gates

	for n := 7; n < 7+5; n++ {
		if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", n, "closed"))); rec.Code != 204 {
			t.Fatalf("close of %d: status = %d, want 204", n, rec.Code)
		}
	}

	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks from five overlapping closes, want the member dispatched once: %+v", len(tasks), tasks)
	}
	// The key that absorbs the overlap: the dispatch identity of the object
	// the burst readied, so a queue with de-duplication squelches the four
	// deliveries that asked the same question second
	// (§forgejo/webhook/the-pipeline).
	if !strings.HasPrefix(tasks[0].DedupKey, "forgejoeng-o/r-issue-20-implement-") {
		t.Errorf("dedup key = %q, want the identity of issue 20's implement", tasks[0].DedupKey)
	}
	// Each of the five walks did reach the member — the overlap is absorbed
	// after the asking, not by reading less graph: every delivery named the
	// same object, and four of them were told it was already dispatched.
	if n := api.callCount("GetIssue:r/20"); n < 5 {
		t.Errorf("the member was read %d times, want every delivery to have reached it", n)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 20})
	if row.Dispatched {
		t.Errorf("the member's last row dispatched %+v, want the overlap spaced", row)
	}
	if want := "the re-fire is bounded"; !strings.Contains(row.Reason, want) {
		t.Errorf("reason = %q, want it to name %q", row.Reason, want)
	}
}

// TestHandler_ClosePastTheGraphBudgetFailsTheRead: the bound the map states
// beside the table is one delivery's, and a close whose graph is deeper than
// the bound fails the read rather than cascading the part of it the walk
// reached. The delivery holds off naming the failure and the sweep is what
// asks again — the ceiling the map states is what a burst is affordable
// under, because one delivery's reach is priced rather than unbounded
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/invalidation-map,
// s-git/maitred#246, s-git/maitred#256).
func TestHandler_ClosePastTheGraphBudgetFailsTheRead(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// A chain of closed issues longer than the bound: the graph is wider than
	// one delivery may read, and no part of it may be passed off as whole.
	for i := 1; i <= maxCascadeWalkReads; i++ {
		api.issues[i] = testIssue(i, "closed")
		api.blocks[i] = []Issue{*testIssue(i+1, "closed")}
	}

	if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 1, "closed"))); rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks from a walk that could not be paid for, want none: %+v", len(tasks), tasks)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 1})
	if row.Dispatched {
		t.Errorf("the close dispatched %+v, want a hold-off naming the failed read", row)
	}
	for _, want := range []string{"could not be proven", errCascadeWalkBudget.Error(), "reconciliation sweep"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("reason = %q, want it to name %q", row.Reason, want)
		}
	}
	if n := api.callCount("IssueBlocks:"); n != maxCascadeWalkReads {
		t.Errorf("%d graph read(s), want the walk to stop at its bound of %d", n, maxCascadeWalkReads)
	}
}

// TestHandler_IssueClosed_ReFetchDisprovesItReachesNothing: the close's entry
// is resolved over the graph the delivery has in hand, and the re-fetch hands
// one over only of an issue it says closed. A stale or replayed close whose
// re-fetch reads the issue open therefore decides its object alone — no walk,
// no dispatch, and no row written about an issue it never reached. The state
// winning over the delivery is stated where the graph is bought rather than
// left to what the walk happens to find
// (§forgejo/decisions/the-decision-function,
// §forgejo/decisions/unblock-cascade, §forgejo/webhook/re-fetch,
// s-git/maitred#256).
func TestHandler_IssueClosed_ReFetchDisprovesItReachesNothing(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	// The delivery says issue 7 closed; the forge says it is open again. The
	// graph is whole and says issue 20 is newly ready — issue 9 is closed and
	// is 20's only blocker — so a walk run on a close the state disproves would
	// cascade through 9 and dispatch 20's `implement`.
	api.issues[7] = testIssue(7, "open")
	api.issues[9] = testIssue(9, "closed")
	api.issues[20] = testIssue(20, "open")
	api.blocks[7] = []Issue{*testIssue(9, "closed")}
	api.blocks[9] = []Issue{*testIssue(20, "open")}
	api.deps[20] = []Issue{*testIssue(9, "closed")}

	if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed"))); rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks from a close the state disproves, want none: %+v", len(tasks), tasks)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 7})
	if row.Dispatched {
		t.Errorf("the close dispatched %+v, want the hold-off naming the state", row)
	}
	for _, want := range []string{`is "open", not closed`, "issue.state"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("reason = %q, want it to name %q", row.Reason, want)
		}
	}
	// No walk ran, so nothing beside the close was decided: the graph went
	// unread and no row of this delivery's can quote an issue it never reached.
	if n := api.callCount("IssueBlocks:"); n != 0 {
		t.Errorf("%d graph read(s), want a disproved close to buy none", n)
	}
	for _, tr := range eng.Tracked() {
		if tr.Key != (Key{Repo: "o/r", Kind: KindIssue, Number: 7}) {
			t.Errorf("recorded %s: %q, want a row for the close alone", tr.Key.String(), tr.Decision.Reason)
		}
	}
}
