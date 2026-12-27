// Package hygiene holds the guards over the repository tree itself rather
// than over any engine behaviour: the assertions that the mirror to the
// public forge stays free of site-specific references no matter what is
// committed next.
//
// The guard enumerates the tree as the mirror publishes it — the paths in
// git's index — and fails on any file carrying a reference the site must
// never publish (maitred#334). Because that mirror publishes whatever is
// committed, a site-specific reference becomes public even when no code
// reads it.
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

// refsFromRemote derives the references the site must never publish from the
// remote a checkout was cloned from: its host, that host's parent domain
// (where the host is a subdomain, which is where the zone's mail domain
// lives) and the organisation the repository sits under. The repository name
// itself is absent: it is the public half of the citation.
//
// The set cannot be spelled out in this file. No encoding of a short word
// stays confidential in a published tree, since whatever lets the scanner
// match the word lets a reader recover it, so a literal here — split or not —
// would be the leak this guard exists to prevent. The remote URL holds the
// same values in .git/config, which the mirror never publishes.
func refsFromRemote(remote string) []string {
	host, path := splitRemote(remote)
	if host == "" {
		// A remote that is a filesystem path names a directory, not a site:
		// its parent directory is nobody's organisation.
		return nil
	}
	refs := []string{host}
	if labels := strings.Split(host, "."); len(labels) > 2 {
		refs = append(refs, strings.Join(labels[1:], "."))
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) > 1 {
		for _, org := range segments[:len(segments)-1] {
			if org = strings.TrimSuffix(org, ".git"); org != "" {
				refs = append(refs, org)
			}
		}
	}
	return refs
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
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("enumerate the tracked tree: %v", err)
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
	out, err := exec.Command("git", "-C", root, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func scanFile(t *testing.T, path, rel string, refs []string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Git holds content the mirror publishes even where the worktree has
		// moved on, so an unreadable tracked path is reported rather than
		// passed over.
		return []string{rel + ": tracked but absent from the worktree: stage the deletion so the guard reads what the mirror publishes"}
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	// Forge logins resolve in any capitalisation, so the comparison folds
	// case rather than trusting one spelling.
	folded := make([]string, len(refs))
	for i, ref := range refs {
		folded[i] = strings.ToLower(ref)
	}

	var hits []string
	for i, line := range strings.Split(string(data), "\n") {
		foldedLine := strings.ToLower(line)
		for j, ref := range folded {
			if strings.Contains(foldedLine, ref) {
				hits = append(hits, fmt.Sprintf("%s:%d: %q", rel, i+1, refs[j]))
			}
		}
	}
	return hits
}

// scanTree reports every reference the listed paths carry, so the scan covers
// the whole list rather than the first entry that happens to match.
func scanTree(t *testing.T, root string, paths, refs []string) []string {
	t.Helper()
	var hits []string
	for _, rel := range paths {
		hits = append(hits, scanFile(t, filepath.Join(root, filepath.FromSlash(rel)), rel, refs)...)
	}
	return hits
}

func TestTreeCarriesNoForbiddenRef(t *testing.T) {
	root := repoRoot(t)
	remote := remoteURL(t, root)
	refs := refsFromRemote(remote)
	if len(refs) == 0 {
		t.Skipf("remote %q names no site to guard against: run the guard in a clone of the internal forge", remote)
	}
	t.Logf("guarding against %q", refs)

	hits := scanTree(t, root, trackedFiles(t, root), refs)
	if len(hits) > 0 {
		t.Errorf("%d site-specific reference(s) in the published tree, checked against %q from remote %q:", len(hits), refs, remote)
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

var exampleRefs = []string{"forge.example.com", "example.com", "s-example"}

// TestDerivedRefsStillDetectTheirWords pins the derivation and the scan
// together on a site made of example.com names, so the mechanism the guard
// relies on is checked at every commit whatever the checkout's remote holds.
func TestDerivedRefsStillDetectTheirWords(t *testing.T) {
	refs := refsFromRemote("https://forge.example.com/s-example/maitred.git")
	if !slices.Equal(refs, exampleRefs) {
		t.Fatalf("refs = %q; want %q", refs, exampleRefs)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "leaked.md")
	body := "an innocuous line\n" +
		"a mail to someone@" + refs[1] + "\n" +
		"a citing " + strings.ToUpper(refs[2]) + "/maitred#1\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	hits := scanFile(t, path, "leaked.md", refs)
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d (%v)", len(hits), hits)
	}
	for _, want := range []string{":2:", ":3:"} {
		if !strings.Contains(strings.Join(hits, " "), want) {
			t.Errorf("hits %q: want a report for line %s", hits, want)
		}
	}
}

// TestScanTreeReadsEveryPathItIsGiven is the scan's own control: a list
// walked past its second entry, or a path joined wrongly, would report a
// clean tree whatever the files hold.
func TestScanTreeReadsEveryPathItIsGiven(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatalf("make fixture directory: %v", err)
	}
	fixture := map[string]string{
		"clean.md":       "an innocuous line\n",
		"nested/leak.md": "a citing " + exampleRefs[2] + "/maitred#1\n",
		"last.md":        "a mail to someone@" + exampleRefs[1] + "\n",
	}
	for rel, body := range fixture {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	hits := scanTree(t, dir, []string{"clean.md", "nested/leak.md", "last.md"}, exampleRefs)
	if len(hits) != 2 {
		t.Fatalf("want a hit from each of the two leaking files, got %v", hits)
	}
	for _, want := range []string{"nested/leak.md:1", "last.md:1"} {
		if !strings.Contains(strings.Join(hits, " "), want) {
			t.Errorf("hits %q: want one reporting %s", hits, want)
		}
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
