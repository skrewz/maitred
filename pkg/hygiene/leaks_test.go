// Package hygiene holds the guards over the repository tree itself rather
// than over any engine behaviour: the assertions that the mirror to the
// public forge stays free of site-specific references no matter what is
// committed next.
//
// The guard enumerates the tree as the mirror publishes it — the paths in
// git's index — and fails on any path, or any file, carrying a reference the
// site must never publish (maitred#334). Because that mirror publishes
// whatever is committed, a site-specific reference becomes public even when
// no code reads it.
package hygiene

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// publicForgeHost is the public forge this repository is mirrored to. It is
// public information the tree already links, and a checkout whose remote is it
// is the mirror itself, where the guard has nothing left to withhold.
const publicForgeHost = "github.com"

// replicatedAsIs names the tracked paths the mirror is ruled to publish
// exactly as this tree holds them (maitred#334). CODEOWNERS is the one so far:
// a grant line has to name a team at the forge this repository is served from
// to be worth anything there, and that form carries the organisation word. The
// ruling is about that word and no wider: the guard still weighs these paths
// against the site's locations, and a path that has stopped carrying the ruled
// word has stopped earning its place on this list.
var replicatedAsIs = []string{"CODEOWNERS"}

// gitConfig runs git's own reader over the checkout. An absent key is git's way
// of answering nothing (exit 1); any other fault is git's own, and git's reason
// rides along with it, so a corrupt config cannot read as an absent one.
func gitConfig(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "config"}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return ""
	}
	if err != nil {
		t.Fatalf("git config %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out)
}

// publishesNothing reports the declaration a checkout carries that it publishes
// nothing. It lives in that checkout's own git config, which the mirror does
// not publish, so unlike the site's names it can never travel into the tree —
// and reading it --local keeps one machine-wide key from standing the guard
// down in every checkout a machine holds.
func publishesNothing(t *testing.T, root string) bool {
	t.Helper()
	return strings.TrimSpace(gitConfig(t, root, "--local", "--bool", "hygiene.skip")) == "true"
}

// siteRefs are the names a sync of this tree would publish, kept apart by what
// they are: the site's locations — its host and, where the host is a subdomain,
// the parent domain the zone's mail lives at — and the organisation the
// repository sits under. They are kept apart because the ruling above covers
// the organisation word alone.
type siteRefs struct {
	locations []string
	org       string
}

// all lists every name the guard weighs.
func (r siteRefs) all() []string {
	if r.org == "" {
		return r.locations
	}
	return append(slices.Clone(r.locations), r.org)
}

// organisation names the one reference a ruling may exempt, and is empty in a
// checkout whose remote carries no organisation to exempt.
func (r siteRefs) organisation() []string {
	if r.org == "" {
		return nil
	}
	return []string{r.org}
}

// refsFromRemote derives the references the site must never publish from the
// remote a checkout was cloned from: its host, that host's parent domain
// (where the host is a subdomain, which is where the zone's mail domain
// lives) and the organisation the repository sits under. The repository name
// itself is absent: it is the public half of the citation. The values live
// only in the checkout's .git/config, which the mirror never publishes.
func refsFromRemote(remote string) siteRefs {
	host, path := splitRemote(remote)
	if host == "" {
		// A remote that is a filesystem path names a directory, not a site:
		// its parent directory is nobody's organisation.
		return siteRefs{}
	}
	refs := siteRefs{locations: []string{host}}
	if labels := strings.Split(host, "."); len(labels) > 2 {
		refs.locations = append(refs.locations, strings.Join(labels[1:], "."))
	}
	if segments := strings.Split(strings.Trim(path, "/"), "/"); len(segments) == 2 {
		refs.org = strings.TrimSuffix(segments[0], ".git")
	}
	return refs
}

// guardPlan is what asking a checkout about its site yields: the references a
// sync of this tree would publish, or the reason the guard reports that it read
// nothing rather than approving whatever the tree holds.
type guardPlan struct {
	refs siteRefs
	skip string
	fail string
}

// planFor decides the tree check's stance.
func planFor(remote string, declared bool) guardPlan {
	if host, _ := splitRemote(remote); host == publicForgeHost {
		return guardPlan{skip: "this checkout is a clone of the public forge, whose tree is published already"}
	}
	refs := refsFromRemote(remote)
	if len(refs.locations) > 0 {
		if refs.org == "" {
			return guardPlan{fail: "the remote names a host but its path is not host/organisation/repository, so the organisation half of the check would not run: check the remote's shape"}
		}
		return guardPlan{refs: refs}
	}
	if declared {
		return guardPlan{skip: "this checkout declares it publishes nothing (git config hygiene.skip)"}
	}
	return guardPlan{fail: "the checkout's remote names no site, so nothing was checked: run the guard in a clone of the internal forge, and reach for git config hygiene.skip true only in a checkout that will never publish anything"}
}

// splitRemote separates a remote's host from its path across the URL and the
// scp-like ssh form; a local-path remote has no host to name.
func splitRemote(remote string) (host, path string) {
	switch {
	case remote == "":
		return "", ""
	case strings.Contains(remote, "://"):
		u, err := url.Parse(remote)
		if err != nil {
			return "", ""
		}
		return u.Hostname(), u.Path
	case strings.HasPrefix(remote, "/"):
		return "", remote
	default:
		host, path, found := strings.Cut(remote, ":")
		if !found {
			return "", remote
		}
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		return host, path
	}
}

// trackedFiles is the tree the mirror publishes: every path in git's index,
// which includes a path added despite naming a pattern in .gitignore.
func trackedFiles(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "ls-files", "-z")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("enumerate the tracked tree: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var paths []string
	for _, path := range strings.Split(string(out), "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func remoteURL(t *testing.T, root string) string {
	t.Helper()
	return strings.TrimSpace(gitConfig(t, root, "--local", "--get", "remote.origin.url"))
}

// scanFile weighs one path — its name and then its lines — against refs. It
// also reports whether the path went unread: git's index hands the mirror
// content the worktree no longer holds, and content nobody read is not
// evidence of anything.
func scanFile(t *testing.T, path, rel string, refs []string) (hits []string, unread bool) {
	t.Helper()
	// Forge logins resolve in any capitalisation, so the comparison folds
	// case rather than trusting one spelling.
	folded := make([]string, len(refs))
	for i, ref := range refs {
		folded[i] = strings.ToLower(ref)
	}

	// A path reaches the mirror as part of a clickable URL, so one carrying a
	// site name leaks without a single byte of content changing.
	foldedPath := strings.ToLower(rel)
	for _, ref := range folded {
		if strings.Contains(foldedPath, ref) {
			return []string{rel + ": site-specific reference in the path"}, false
		}
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}

	for i, line := range strings.Split(string(data), "\n") {
		foldedLine := strings.ToLower(line)
		// The references nest, the host containing its parent domain, so one
		// line may match more than one: report each line once, to keep the
		// count of leaks honest.
		for _, ref := range folded {
			if strings.Contains(foldedLine, ref) {
				// Test output is quoted into forge-facing text, so a hit is
				// reported by its location only, never by the word it matched.
				hits = append(hits, fmt.Sprintf("%s:%d: site-specific reference", rel, i+1))
				break
			}
		}
	}
	return hits, false
}

func TestTreeCarriesNoForbiddenRef(t *testing.T) {
	root := repoRoot(t)
	plan := planFor(remoteURL(t, root), publishesNothing(t, root))
	if plan.fail != "" {
		t.Fatal(plan.fail)
	}
	if plan.skip != "" {
		t.Skip(plan.skip)
	}
	refs := plan.refs
	t.Logf("guarding against %d reference(s) derived from the remote", len(refs.all()))

	var hits, ruled, unread []string
	ruledPaths := 0
	for _, rel := range trackedFiles(t, root) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		// A ruled path is weighed against the site's locations, the
		// organisation word alone set aside for its ruling; any other path is
		// weighed against every derived name.
		weighed, exempt := refs.all(), siteRefs{}.organisation()
		if slices.Contains(replicatedAsIs, rel) {
			weighed, exempt = refs.locations, refs.organisation()
			ruledPaths++
		}
		found, missing := scanFile(t, full, rel, weighed)
		if missing {
			unread = append(unread, rel)
			continue
		}
		hits = append(hits, found...)
		if exempt == nil {
			continue
		}
		carried, _ := scanFile(t, full, rel, exempt)
		if len(carried) == 0 {
			t.Errorf("%s is ruled to replicate as-is but carries none of what the ruling covers: retract the ruling", rel)
		}
		ruled = append(ruled, carried...)
	}
	// The exemption reaches the listed paths and no further, and each earns its
	// place by carrying the reference the ruling is about.
	if ruledPaths != len(replicatedAsIs) {
		t.Errorf("%d path(s) exempted where the ruling names %d", ruledPaths, len(replicatedAsIs))
	}
	// A path the guard could not read is its own finding, so the count of
	// leaks stays the number it claims to be.
	if len(unread) > 0 {
		t.Errorf("%d tracked path(s) absent from the worktree, so never read — the index hands their content to the mirror whatever the worktree holds:", len(unread))
		for _, rel := range unread {
			t.Error(rel + ": tracked but never read")
		}
	}
	if len(hits) > 0 {
		t.Errorf("%d site-specific reference(s) in the published tree, checked against %d name(s) derived from the remote, and %d reference(s) knowingly published in the %d path(s) ruled to replicate as-is:",
			len(hits), len(refs.all()), len(ruled), ruledPaths)
		for _, hit := range hits {
			t.Error(hit)
		}
	}
}

// TestTrackedFileListIsNotEmpty tests the enumeration the scan depends on: a
// list that came back empty would approve whatever the tree holds.
func TestTrackedFileListIsNotEmpty(t *testing.T) {
	paths := trackedFiles(t, repoRoot(t))
	if len(paths) < 50 {
		t.Fatalf("enumerated %d paths; want the whole repository", len(paths))
	}
	for _, want := range []string{"go.mod", "AGENTS.md", "CODEOWNERS"} {
		if !slices.Contains(paths, want) {
			t.Errorf("enumeration lacks %s", want)
		}
	}
}

var exampleRefs = siteRefs{locations: []string{"forge.example.com", "example.com"}, org: "s-example"}

// TestCheckoutStancesPinTheGate pins the gate itself: every transport yields
// the names it should, and the two checkouts that stand down are the declared
// ones — a remote naming no site fails rather than passing.
func TestCheckoutStancesPinTheGate(t *testing.T) {
	for _, test := range []struct {
		name     string
		remote   string
		declared bool
		refs     siteRefs
		skip     bool
		fail     bool
	}{
		{name: "https", remote: "https://forge.example.com/s-example/maitred.git", refs: exampleRefs},
		{name: "scp-like", remote: "git@forge.example.com:s-example/maitred.git", refs: exampleRefs},
		{name: "ssh with port", remote: "ssh://git@forge.example.com:22/s-example/maitred.git", refs: exampleRefs},
		{name: "public forge", remote: "https://github.com/someone/maitred.git", skip: true},
		{name: "local path", remote: "/srv/git/maitred.git", fail: true},
		{name: "no remote", remote: "", fail: true},
		{name: "site host, root-level repository", remote: "https://forge.example.com/maitred.git", fail: true},
		{name: "site host, nested group", remote: "https://forge.example.com/infra/s-example/maitred.git", fail: true},
		{name: "declared quiet", remote: "", declared: true, skip: true},
	} {
		plan := planFor(test.remote, test.declared)
		switch {
		case (plan.fail != "") != test.fail:
			t.Errorf("%s: fail=%q, want fail=%v", test.name, plan.fail, test.fail)
		case (plan.skip != "") != test.skip:
			t.Errorf("%s: skip=%q, want skip=%v", test.name, plan.skip, test.skip)
		case !slices.Equal(plan.refs.locations, test.refs.locations) || plan.refs.org != test.refs.org:
			t.Errorf("%s: refs = %+v; want %+v", test.name, plan.refs, test.refs)
		}
	}
}

// TestDeclarationReadIsTheGate pins the read the fail-closed promise rests on:
// the only positive reason a checkout stands down is a key in its git config,
// which the mirror does not publish.
func TestDeclarationReadIsTheGate(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if publishesNothing(t, dir) {
		t.Error("an undeclared checkout reads as one that publishes nothing")
	}
	gitConfig(t, dir, "--local", "hygiene.skip", "true")
	if !publishesNothing(t, dir) {
		t.Error("a checkout declaring it publishes nothing reads as one that does not")
	}
	gitConfig(t, dir, "--local", "hygiene.skip", "false")
	if publishesNothing(t, dir) {
		t.Error("a declaration set to false reads as a declaration")
	}
}

// TestDerivedRefsStillDetectTheirWords pins the scan on a site made of
// example.com names, so the mechanism the guard relies on is checked at every
// commit whatever the checkout's remote holds.
func TestDerivedRefsStillDetectTheirWords(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "leaked.md")
	body := "an innocuous line\n" +
		"a mail to someone@" + exampleRefs.locations[1] + "\n" +
		"a citing " + strings.ToUpper(exampleRefs.org) + "/maitred#1\n" +
		"a host " + exampleRefs.locations[0] + " naming two of them\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	hits, unread := scanFile(t, path, "leaked.md", exampleRefs.all())
	if unread {
		t.Fatalf("the fixture went unread")
	}
	if len(hits) != 3 {
		t.Fatalf("want 3 hits, got %d (%v)", len(hits), hits)
	}
	for _, want := range []string{":2:", ":3:", ":4:"} {
		if !strings.Contains(strings.Join(hits, " "), want) {
			t.Errorf("hits %q: want a report for line %s", hits, want)
		}
	}

	// Content git's index still carries after the worktree dropped it is
	// reported as unread rather than passed over: the mirror publishes the
	// index.
	_, goneUnread := scanFile(t, filepath.Join(dir, "gone.md"), "gone.md", exampleRefs.all())
	if !goneUnread {
		t.Error("a tracked path absent from the worktree read as though it had been scanned")
	}

	// A path is published alongside its contents, so a name carrying one of
	// the references is reported for its name alone.
	leakedName := exampleRefs.org + ".md"
	fixture := filepath.Join(dir, leakedName)
	if err := os.WriteFile(fixture, []byte("an innocuous line\n"), 0o644); err != nil {
		t.Fatalf("write the path fixture: %v", err)
	}
	nameHits, _ := scanFile(t, fixture, leakedName, exampleRefs.all())
	if len(nameHits) != 1 {
		t.Fatalf("a path carrying a reference reported %q; want one report", nameHits)
	}
	if !strings.HasSuffix(nameHits[0], " in the path") {
		t.Errorf("report %q: want it to name the path as the carrier", nameHits[0])
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate this test's source")
	}
	dir := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the guard's source")
		}
		dir = parent
	}
}
