// Package hygiene holds the guards over the repository tree itself rather
// than over any engine behaviour: the assertions that the mirror to the
// public forge stays free of site-specific references no matter what is
// committed next.
//
// The guard reads the tree as the mirror publishes it — the paths in git's
// index and the bytes the index holds for them — and fails on any path, or any
// file, carrying a reference the site must never publish (maitred#334). Because
// that mirror publishes whatever is committed, a site-specific reference
// becomes public even when no code reads it.
package hygiene

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// publicForgeHost is the public forge this repository is mirrored to.
const publicForgeHost = "github.com"

// publicMirrorPath is this repository's path on the public forge; a repository
// of this name under any other account is not the mirror.
const publicMirrorPath = "skrewz/maitred"

// replicatedAsIs names the tracked paths the mirror is ruled to publish
// exactly as this tree holds them (maitred#334). CODEOWNERS is the one so far:
// a grant line has to name a team at the forge this repository is served from
// to be worth anything there, and that form carries the organisation word. The
// ruling is about that word and no wider: the guard still weighs these paths
// against the site's locations, and a path that has stopped carrying a grant in
// that form has stopped earning its place on this list.
var replicatedAsIs = []string{"CODEOWNERS"}

// qualifiedGrant is the @organisation/team form a CODEOWNERS grant takes when
// it names a team on the forge this repository is served from. The grant's
// shape, not the derived organisation word, is what earns a ruled path its
// exemption: a fork-shaped remote derives the forker's account, a word no line
// of the tree carries, so a word-keyed cross-check would fail every run in a
// fork while pointing at the edit that disarms it (maitred#334).
var qualifiedGrant = regexp.MustCompile(`@[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*`)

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

// refsFromRemote derives the references the site must never publish from the
// remote a checkout was cloned from: its host, that host's parent domain
// (where the host is a subdomain, which is where the zone's mail domain
// lives) and the organisation the repository sits under. The repository name
// itself is absent: it is the public half of the citation. The values live
// only in the checkout's .git/config, which the mirror never publishes.
//
// A fork of this repository on the site's forge has the same shape, and a
// remote-only derivation cannot tell the two apart: there the organisation half
// reads the fork's account, a word no line of this tree carries. The ruled
// path's own weighing still runs, so the locations stay covered there.
func refsFromRemote(remote string) siteRefs {
	host, path := splitRemote(remote)
	if host == "" {
		// A remote that is a filesystem path names a directory, not a site:
		// its parent directory is nobody's organisation.
		return siteRefs{}
	}
	if host == publicForgeHost {
		// Some other repository on the public forge — a fork, a re-mirror —
		// names no site either, and its host is public surface this tree links
		// freely. The mirror's own clone is answered before this runs.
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
	if isPublicMirror(remote) {
		return guardPlan{skip: "this checkout is a clone of the public mirror, whose tree is published already"}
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

// isPublicMirror reports a remote as the public mirror of this repository: the
// forge's host and this repository's path there, read across the URL and
// scp-like forms and an optional ".git" suffix.
func isPublicMirror(remote string) bool {
	host, path := splitRemote(remote)
	if host != publicForgeHost {
		return false
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(path, "/")), ".git") == publicMirrorPath
}

// splitRemote separates a remote's host from its path across the URL and the
// scp-like ssh form; a local-path remote has no host to name. A site host is a
// domain, which holds a dot, so an scp-like half without one — a Windows
// drive-letter path reaching here as C:/repos — names no host either. Hosts
// are case-insensitive, so the host comes back folded for the comparisons.
func splitRemote(remote string) (host, path string) {
	switch {
	case remote == "":
		return "", ""
	case strings.Contains(remote, "://"):
		u, err := url.Parse(remote)
		if err != nil {
			return "", ""
		}
		return strings.ToLower(u.Hostname()), u.Path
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
		if !strings.Contains(host, ".") {
			return "", remote
		}
		return strings.ToLower(host), path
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

// publishedContent is the bytes a commit would carry for a tracked path: the
// blob git's index holds for it, however the worktree has since changed. The
// mirror publishes the index, so weighing the worktree instead would let a
// reference staged and then overwritten clean ride a commit unseen.
func publishedContent(t *testing.T, root, rel string) []byte {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "cat-file", "blob", ":"+rel)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("read the published content of %s: %v: %s", rel, err, strings.TrimSpace(stderr.String()))
	}
	return out
}

// scanFile weighs one path — its name and then the lines it carries — against
// a site's references. A hit on one of the site's locations is always a leak; a
// hit on the organisation is the ruling's cost, tallied apart rather than
// failed, and only on a ruled path.
func scanFile(rel string, content []byte, refs siteRefs, ruled bool) (leaks, ruledHits []string) {
	// Forge logins resolve in any capitalisation, so the comparison folds
	// case rather than trusting one spelling.
	locations := make([]string, len(refs.locations))
	for i, location := range refs.locations {
		locations[i] = strings.ToLower(location)
	}
	org := strings.ToLower(refs.org)

	// The references nest, the host containing its parent domain, so the
	// locations are weighed first and each line earns at most one report, to
	// keep the count of leaks honest.
	weigh := func(folded string) (leak, exempt bool) {
		for _, location := range locations {
			if strings.Contains(folded, location) {
				return true, false
			}
		}
		if org != "" && strings.Contains(folded, org) {
			return !ruled, ruled
		}
		return false, false
	}

	// A path reaches the mirror as part of a clickable URL, so one carrying a
	// site name leaks without a single byte of content changing.
	if leak, exempt := weigh(strings.ToLower(rel)); leak {
		return []string{rel + ": site-specific reference in the path"}, nil
	} else if exempt {
		return nil, []string{rel + ": site-specific reference in the path"}
	}

	for i, line := range strings.Split(string(content), "\n") {
		// Test output is quoted into forge-facing text, so a hit is reported
		// by its location only, never by the word it matched.
		hit := fmt.Sprintf("%s:%d: site-specific reference", rel, i+1)
		if leak, exempt := weigh(strings.ToLower(line)); leak {
			leaks = append(leaks, hit)
		} else if exempt {
			ruledHits = append(ruledHits, hit)
		}
	}
	return leaks, ruledHits
}

// scanTree weighs the tree a commit would publish — every path in git's index,
// by name and by the bytes the index holds for it — against a site's
// references, counts the paths ruled to replicate as-is, and reports a ruled
// path whose ruling has gone stale rather than keeping it silently.
func scanTree(t *testing.T, root string, refs siteRefs) (leaks, ruled, stale []string, ruledPaths int) {
	for _, rel := range trackedFiles(t, root) {
		ruledPath := slices.Contains(replicatedAsIs, rel)
		content := publishedContent(t, root, rel)
		found, carried := scanFile(rel, content, refs, ruledPath)
		leaks = append(leaks, found...)
		if ruledPath {
			ruledPaths++
			if !qualifiedGrant.Match(content) {
				stale = append(stale, rel+": ruled to replicate as-is but carrying no qualified @organisation/team grant: retract the ruling or restore a grant in that form")
			}
			ruled = append(ruled, carried...)
		}
	}
	return leaks, ruled, stale, ruledPaths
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

	hits, ruled, stale, ruledPaths := scanTree(t, root, refs)
	// The exemption reaches the listed paths and no further.
	if ruledPaths != len(replicatedAsIs) {
		t.Errorf("%d path(s) exempted where the ruling names %d", ruledPaths, len(replicatedAsIs))
	}
	// A ruled path's exemption is earned by the grant form the ruling exists
	// for; a stale ruling is an exemption nobody granted.
	for _, report := range stale {
		t.Error(report)
	}
	// What a quiet guard knowingly publishes stays on the record.
	t.Logf("%d reference(s) knowingly published in the %d path(s) ruled to replicate as-is", len(ruled), ruledPaths)
	if len(hits) > 0 {
		t.Errorf("%d site-specific reference(s) in the published tree, checked against %d name(s) derived from the remote:",
			len(hits), len(refs.all()))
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

// TestStagedContentIsWhatTheGuardWeighs pins which tree the guard reads. The
// mirror publishes the index, so a reference that is staged and then
// overwritten with clean bytes — or whose path the worktree has dropped — must
// still be a leak rather than a pass.
func TestStagedContentIsWhatTheGuardWeighs(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, strings.TrimSpace(string(out)))
	}
	path := filepath.Join(dir, "leaked.md")
	if err := os.WriteFile(path, []byte("a host "+exampleRefs.locations[0]+"\n"), 0o644); err != nil {
		t.Fatalf("write the leaking fixture: %v", err)
	}
	if out, err := exec.Command("git", "-C", dir, "add", "leaked.md").CombinedOutput(); err != nil {
		t.Fatalf("stage the fixture: %v: %s", err, strings.TrimSpace(string(out)))
	}
	for _, shape := range []struct {
		name   string
		adjust func() error
	}{
		{"worktree overwritten clean", func() error { return os.WriteFile(path, []byte("an innocuous line\n"), 0o644) }},
		{"worktree path removed", func() error { return os.Remove(path) }},
	} {
		if err := shape.adjust(); err != nil {
			t.Fatalf("%s: %v", shape.name, err)
		}
		leaks, _, _, _ := scanTree(t, dir, exampleRefs)
		if len(leaks) != 1 {
			t.Errorf("with the %s, the scan reported %q; want the one leak the index still carries", shape.name, leaks)
		}
	}
}

// TestRuledPathCrossCheckIsPinned pins the cross-check itself, which is the
// only thing between a stale ruling and a green run: a ruled path carrying no
// qualified grant reports although nothing leaks, and one carrying a grant —
// of any account, since the shape and not the derived word is what the ruling
// exists for — reports nothing.
func TestRuledPathCrossCheckIsPinned(t *testing.T) {
	for _, test := range []struct {
		name   string
		owners string
		stale  int
	}{
		{name: "grant of the derived organisation", owners: "* @" + exampleRefs.org + "/review-security", stale: 0},
		{name: "grant of another account, the fork shape", owners: "* @someone/review-security", stale: 0},
		{name: "no qualified grant to rule on", owners: "* @someone", stale: 1},
	} {
		dir := t.TempDir()
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, strings.TrimSpace(string(out)))
		}
		if err := os.WriteFile(filepath.Join(dir, "CODEOWNERS"), []byte(test.owners+"\n"), 0o644); err != nil {
			t.Fatalf("write the ruled fixture: %v", err)
		}
		if out, err := exec.Command("git", "-C", dir, "add", "CODEOWNERS").CombinedOutput(); err != nil {
			t.Fatalf("stage the ruled fixture: %v: %s", err, strings.TrimSpace(string(out)))
		}
		leaks, _, stale, ruledPaths := scanTree(t, dir, exampleRefs)
		if len(leaks) != 0 {
			t.Errorf("%s: the scan leaked %q; want a clean tree", test.name, leaks)
		}
		if ruledPaths != 1 {
			t.Errorf("%s: %d ruled path(s) counted; want the one fixture", test.name, ruledPaths)
		}
		if len(stale) != test.stale {
			t.Errorf("%s: %d stale-ruling report(s) %q; want %d", test.name, len(stale), stale, test.stale)
		}
	}
}

// TestCheckoutStancesPinTheGate pins the gate itself: every transport yields
// the names it should, and the checkouts that stand down are the mirror itself
// and the declared ones — a remote naming no site, and one on the public forge
// that is not this repository's mirror, fails rather than passes.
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
		{name: "public mirror", remote: "https://github.com/" + publicMirrorPath + ".git", skip: true},
		{name: "public mirror, scp-like", remote: "git@" + publicForgeHost + ":" + publicMirrorPath + ".git", skip: true},
		{name: "public mirror, other casing", remote: "https://GitHub.com/" + strings.ToUpper(publicMirrorPath) + ".git", skip: true},
		{name: "public forge, not the mirror", remote: "https://github.com/someone/maitred.git", fail: true},
		{name: "public forge, another repository", remote: "https://github.com/" + publicMirrorPath + "-fork.git", fail: true},
		{name: "public forge fork, declared quiet", remote: "https://github.com/someone/maitred.git", declared: true, skip: true},
		{name: "local path", remote: "/srv/git/maitred.git", fail: true},
		{name: "no remote", remote: "", fail: true},
		{name: "site host, root-level repository", remote: "https://forge.example.com/maitred.git", fail: true},
		{name: "site host, nested group", remote: "https://forge.example.com/infra/s-example/maitred.git", fail: true},
		{name: "site host, fork of this repository", remote: "https://forge.example.com/someone/maitred.git", refs: siteRefs{locations: exampleRefs.locations, org: "someone"}},
		{name: "drive-letter path", remote: "C:/repos/maitred.git", fail: true},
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
	fixture := []byte("an innocuous line\n" +
		"a mail to someone@" + exampleRefs.locations[1] + "\n" +
		"a citing " + strings.ToUpper(exampleRefs.org) + "/maitred#1\n" +
		"a host " + exampleRefs.locations[0] + " naming two of them\n")

	hits, carried := scanFile("leaked.md", fixture, exampleRefs, false)
	if len(carried) != 0 {
		t.Fatalf("an unruled path tallied %q as a ruling's cost", carried)
	}
	if len(hits) != 3 {
		t.Fatalf("want 3 hits, got %d (%v)", len(hits), hits)
	}
	for _, want := range []string{":2:", ":3:", ":4:"} {
		if !strings.Contains(strings.Join(hits, " "), want) {
			t.Errorf("hits %q: want a report for line %s", hits, want)
		}
	}

	// The ruling exempts the organisation word alone: the same fixture on a
	// ruled path still leaks on the locations and tallies only the line
	// carrying the organisation.
	ruledLeaks, ruledCarried := scanFile("leaked.md", fixture, exampleRefs, true)
	if len(ruledLeaks) != 2 || !strings.Contains(ruledLeaks[0], ":2:") {
		t.Errorf("a ruled path leaked %q; want the two lines carrying a location", ruledLeaks)
	}
	if len(ruledCarried) != 1 || !strings.Contains(ruledCarried[0], ":3:") {
		t.Errorf("a ruled path tallied %q; want the one line carrying the organisation", ruledCarried)
	}

	// A path is published alongside its contents, so a name carrying one of
	// the references is reported for its name alone.
	leakedName := exampleRefs.org + ".md"
	nameHits, _ := scanFile(leakedName, []byte("an innocuous line\n"), exampleRefs, false)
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
