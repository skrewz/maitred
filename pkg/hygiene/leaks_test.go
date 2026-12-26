// Package hygiene holds the guards over the repository tree itself rather
// than over any engine behaviour: the assertions that the mirror to the
// public forge stays free of site-specific references no matter what is
// committed next.
//
// The guard walks the whole tree and fails on any file carrying a reference
// the mirror must never carry (maitred#334). Because that mirror publishes
// whatever is committed, a site-specific reference becomes public even when
// no code reads it.
package hygiene

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// forbiddenRefs lists the references the mirrored tree must never carry,
// assembled at run time from halves so this file names no match.
// TestScannerStillDetectsAssembledRef pins the same word spelled apart a
// second, different way, so editing either half fails there rather than
// turning the guard into a no-op.
var forbiddenRefs = []string{"s-" + "git"}

func TestTreeCarriesNoForbiddenRef(t *testing.T) {
	root := repoRoot(t)
	patterns := ignorePatterns(t, root)
	var hits []string
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// VCS state and whatever .gitignore holds out of commits are not
		// mirrored, so the walk passes over them; the root itself is never
		// one of them, or a checkout directory named like a skip would empty
		// the scan.
		if path != root && (d.Name() == ".git" || skipped(patterns, d.Name())) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		hits = append(hits, scanFile(t, path, root)...)
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk the tree at %s: %v", root, walkErr)
	}
	if len(hits) > 0 {
		t.Errorf("%d forbidden site-specific reference(s) in the tree:", len(hits))
		for _, hit := range hits {
			t.Error(hit)
		}
	}
}

func TestScannerStillDetectsAssembledRef(t *testing.T) {
	// The forbidden word spelled apart differently from forbiddenRefs: the two
	// spellings agree only while both halves are intact, so an edit to either
	// fails here rather than silencing the scan.
	const assembled = "s" + "-" + "g" + "i" + "t"
	if len(forbiddenRefs) != 1 || forbiddenRefs[0] != assembled {
		t.Fatalf("forbiddenRefs = %q; want exactly the word %q", forbiddenRefs, assembled)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "leaked.md")
	body := "an innocuous line\n" +
		"one citing " + assembled + "/maitred#1\n" +
		"one citing " + strings.ToUpper(assembled) + "/maitred#2\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	hits := scanFile(t, path, dir)
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d (%v)", len(hits), hits)
	}
	for _, want := range []string{":2:", ":3:"} {
		if !strings.Contains(strings.Join(hits, " "), want) {
			t.Errorf("hits %q: want a report for line %s", hits, want)
		}
	}
}

// ignorePatterns returns the name patterns in .gitignore, so what the guard
// passes over is what git keeps out of commits — and so out of the mirror —
// rather than a second list that drifts away from it. A pattern committed
// despite being ignored (`git add -f`) is the one blind spot the mirror would
// publish and this scan would pass over. A pattern the guard cannot weigh as
// a name — a path with a slash, or a negation — fails the test rather than
// being guessed at, so .gitignore can never widen the blind spot quietly.
func ignorePatterns(t *testing.T, root string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	var patterns []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") || strings.Contains(strings.TrimSuffix(line, "/"), "/") {
			t.Fatalf("path pattern %q in .gitignore: the guard skips by name, so name what it must not skip here instead", line)
		}
		patterns = append(patterns, strings.TrimSuffix(line, "/"))
	}
	return patterns
}

func skipped(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

func scanFile(t *testing.T, path, root string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}

	// Forge logins are case-insensitive, so any other capitalisation of a
	// reference resolves from the public mirror just as this one does: the scan
	// therefore compares lower-cased text.
	folded := make([]string, len(forbiddenRefs))
	for i, ref := range forbiddenRefs {
		folded[i] = strings.ToLower(ref)
	}

	var hits []string
	for i, line := range strings.Split(string(data), "\n") {
		foldedLine := strings.ToLower(line)
		for j, ref := range folded {
			if strings.Contains(foldedLine, ref) {
				hits = append(hits, fmt.Sprintf("%s:%d: %q", rel, i+1, forbiddenRefs[j]))
			}
		}
	}
	return hits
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
