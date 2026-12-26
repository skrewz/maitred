package hygiene

// The leak guard (maitred#334). This repository is mirrored to a public
// forge, so a site-specific reference committed anywhere becomes public
// even when no code reads it. The guard walks the whole tree and fails on
// any file carrying a reference the mirror must never carry.
//
// The forbidden literals are built at run time from halves so the guard's
// own source carries no match, and TestScannerStillDetectsAssembledRef
// proves the halves still assemble into what the scan looks for — the
// guard cannot be silenced by disjointing the very string it names.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// forbiddenRefs lists the references the mirrored tree must never carry.
var forbiddenRefs = []string{"s-" + "git"}

// skipDirNames names the directories the walk never enters: VCS state,
// build output and dependency checkouts, none of which is mirrored.
var skipDirNames = map[string]bool{
	".git":         true,
	"bin":          true,
	"node_modules": true,
}

// skipFileNames names the generated files the walk passes over; they live
// in the working tree between runs and are gitignored, so they never
// reach the mirror.
var skipFileNames = map[string]bool{
	"coverage.out":  true,
	"coverage.html": true,
}

func TestTreeCarriesNoForbiddenRef(t *testing.T) {
	root := repoRoot(t)
	var hits []string
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirNames[d.Name()] || strings.HasPrefix(d.Name(), "maitred-") {
				return filepath.SkipDir
			}
			return nil
		}
		if skipFileNames[d.Name()] {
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
	dir := t.TempDir()
	for _, ref := range forbiddenRefs {
		path := filepath.Join(dir, "leaked.md")
		body := "an innocuous line\none citing " + ref + "/maitred#1\nanother innocuous line\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		hits := scanFile(t, path, dir)
		if len(hits) != 1 {
			t.Fatalf("assembled ref %q: want 1 hit, got %d (%v)", ref, len(hits), hits)
		}
		if !strings.Contains(hits[0], ":2:") {
			t.Errorf("hit %q: want the line-2 report", hits[0])
		}
	}
}

func TestGuardSourceCarriesNoForbiddenRef(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate this test's source")
	}
	for _, hit := range scanFile(t, thisFile, filepath.Dir(thisFile)) {
		t.Errorf("the guard's own source matches what it forbids: %s", hit)
	}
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
	var hits []string
	for i, line := range strings.Split(string(data), "\n") {
		for _, ref := range forbiddenRefs {
			if strings.Contains(line, ref) {
				hits = append(hits, fmt.Sprintf("%s:%d: %q", rel, i+1, ref))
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
