package forgejo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind identifies what a watermark tracks.
type Kind string

// The kinds of tracked object (§forgejo/state/storage). A forest is
// neither an issue nor a pull request, but it shares the store: its
// digest slot is keyed by the forest's ideation root
// (§forgejo/state/forest-digest).
const (
	KindIssue  Kind = "issue"
	KindPR     Kind = "pr"
	KindForest Kind = "forest"
)

// Key identifies a tracked object — an issue, a pull request, or a
// forest's digest slot. It is the watermark store's key: repo + kind +
// number (§forgejo/state/storage).
type Key struct {
	// Repo is the repository's "owner/repo" full name.
	Repo string `json:"repo"`
	// Kind is KindIssue, KindPR or KindForest.
	Kind Kind `json:"kind"`
	// Number is the issue or pull request number; for a forest slot, the
	// ideation root's issue number.
	Number int `json:"number"`
}

// String renders the key as "owner/repo/kind/number" for logging and
// diagnostics.
func (k Key) String() string {
	return fmt.Sprintf("%s/%s/%d", k.Repo, k.Kind, k.Number)
}

// ForestKey returns the store key of the forest named by the ideation
// root at repo#number: one slot per forest, derived from the root the
// decompose decision is made on, so the digest comparison finds it
// (§forgejo/state/forest-digest). The forest kind keeps the slot's
// file distinct from the root issue's own watermark, so a dispatch
// write to the root can never clobber the stored digest.
func ForestKey(repo string, rootNumber int) Key {
	return Key{Repo: repo, Kind: KindForest, Number: rootNumber}
}

// fileName returns the JSON file name for this key. The "/" in the repo
// full name is escaped to "__" so every watermark stays a single file in
// the store directory.
func (k Key) fileName() string {
	return strings.ReplaceAll(k.Repo, "/", "__") + "." + string(k.Kind) + "." + strconv.Itoa(k.Number) + ".json"
}

// slotFile is the file one key's watermark lives in. The store reads and
// writes through it, and a log line naming a fault states the object a
// person has to repair or remove rather than a key they must first turn
// into a path (§forgejo/state/storage).
func (s *Store) slotFile(k Key) string {
	return filepath.Join(s.dir, k.fileName())
}

// Slot is one (action, revision) dispatch record: the shape a
// watermark holds per subject of a fan-out dispatch
// (§forgejo/state/watermark).
type Slot struct {
	// Action is the named action dispatched for this subject.
	Action string `json:"action"`
	// Revision is the digest of this subject's declared inputs the
	// action was dispatched at (§forgejo/state/watermark).
	Revision string `json:"revision"`
	// FiredAt is when this subject last dispatched at Revision, the
	// fan-out's share of the re-fire bound's durable stamp: memory alone
	// would let a crash-loop buy the owed lenses another fan-out every
	// restart (§forgejo/decisions/loop-prevention). Nil where no
	// fan-out landed here since the field existed, which bounds nothing
	// — the same answer an unrecorded revision gives.
	FiredAt *time.Time `json:"fired_at,omitempty"`
}

// Watermark is the "what have I dispatched" record for a single issue or
// pull request (§forgejo/state/watermark); a forest's slot is the same
// record carrying an observation instead of a dispatch
// (§forgejo/state/forest-digest). The main (Action, Revision)
// slot records the object's own singleton dispatches; Subjects carries
// one slot per subject of a fan-out dispatch — the review lenses — so
// two lenses dispatched at the same revision do not hold each other
// off as "already dispatched". Storage stays one file per object
// (§forgejo/state/storage).
type Watermark struct {
	// Action is the named action last dispatched for this key (the
	// decision function's action names).
	Action string `json:"action"`
	// Revision is the digest of the action's declared input set — the
	// one derivation every row, issue-path or pull-request, is watermarked
	// on (§forgejo/state/watermark, s-git/maitred#260).
	Revision string `json:"revision"`
	// FiredAt is when this action last dispatched at Revision. The
	// re-fire bound keeps its stamp in memory, so a restart would admit
	// one re-fire per key per action with no interval spent — a fan-out
	// of agent tasks a crash-loop could buy again on every restart.
	// Recording the fire instant beside the digest carries that stamp
	// across the process boundary, so the bound stays a rate rather than
	// a memory (§forgejo/decisions/loop-prevention). Nil where no singleton
	// dispatch ever wrote one — a forest's digest slot carries an observation,
	// never a dispatch, and a slot an earlier release wrote for a pull-request
	// row holds the pair the bound matches with no instant to pace on, which
	// bounds nothing — the same answer an unrecorded revision gives.
	FiredAt *time.Time `json:"fired_at,omitempty"`
	// Subjects maps each fan-out subject's identity (a review lens's
	// configured login) to the slot dispatched for it. Empty for
	// objects that have only ever seen singleton dispatches, and for
	// watermarks written before the lens list (§forgejo/state/watermark).
	Subjects map[string]Slot `json:"subjects,omitempty"`
	// Digest is a forest's last observed actionable-state digest,
	// stored in the forest's slot under ForestKey
	// (§forgejo/state/forest-digest). Action, Revision and Subjects
	// record what has been dispatched, which says nothing about what was
	// observed, so they stay empty in the forest slot. Issue and PR
	// watermarks never carry it, and omitempty keeps their on-disk files
	// byte-identical to before.
	Digest string `json:"digest,omitempty"`
	// DigestParts carries the same fold's per-component sub-digests
	// alongside Digest, so the digest gate's next observation can name
	// which component of the forest's actionable state moved when it
	// dispatches (§forgejo/decisions/actionable-state-digest,
	// s-git/maitred#209). Like Digest it belongs to the forest slot
	// alone; issue and PR watermarks never carry it, and omitempty
	// keeps their on-disk files byte-identical to before.
	DigestParts map[string]string `json:"digest_parts,omitempty"`
	// ApprovedMembers is the coverage record of the forest's standing
	// approval: the references of the members the last read of the
	// tracker's verdict covered — the forest as it stood when a
	// `forest-review` landed under `approved-forest` standing — stored
	// beside the digest it was folded with (§forgejo/state/forest-digest,
	// s-git/maitred#332). It is the durable answer to a question the
	// digest cannot ask: not whether the graph moved since the read, but
	// which members the read covered. A member the forest gained since
	// that read is absent here, and presence or absence — never a clock
	// — is what decides whether its implementation work may start. Nil
	// when no approval has ever stood at a landed read; issue and PR
	// watermarks never carry it, and omitempty keeps their on-disk files
	// byte-identical to before.
	ApprovedMembers []string `json:"approved_members,omitempty"`
}

// subjectSlot returns the slot recorded for subject, if any.
func (w *Watermark) subjectSlot(subject string) (Slot, bool) {
	if w == nil || w.Subjects == nil {
		return Slot{}, false
	}
	s, ok := w.Subjects[subject]
	return s, ok
}

// subjectSlots returns a copy of the subject-slot map, nil-safe for a
// missing watermark; the copy keeps a merge-save from aliasing the
// record it was merged into (§forgejo/state/watermark).
func (w *Watermark) subjectSlots() map[string]Slot {
	if w == nil || w.Subjects == nil {
		return nil
	}
	m := make(map[string]Slot, len(w.Subjects))
	for k, v := range w.Subjects {
		m[k] = v
	}
	return m
}

// Store persists watermarks as one JSON file per key under a directory
// (§forgejo/state/storage).
type Store struct {
	dir   string
	mu    sync.Mutex // guards locks
	locks map[string]*sync.Mutex
}

// NewStore creates a watermark store rooted at dir, creating the directory
// (and any parents) if it does not exist. A store newly opened on a
// directory a previous instance used sees the watermarks it saved
// (§forgejo/state/persistence).
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create watermark directory %q: %w", dir, err)
	}
	return &Store{
		dir:   dir,
		locks: make(map[string]*sync.Mutex),
	}, nil
}

// WithKeyLock runs fn while holding the per-key lock for key, so a
// read-decide-update sequence for one key cannot interleave with another
// caller's for the same key (§forgejo/state/concurrency).
func (s *Store) WithKeyLock(k Key, fn func()) {
	l := s.lockFor(k)
	l.Lock()
	defer l.Unlock()
	fn()
}

// lockFor returns the per-key mutex for key, so concurrent updates for the
// same key are serialised while different keys proceed in parallel
// (§forgejo/state/concurrency).
func (s *Store) lockFor(k Key) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[k.String()]
	if !ok {
		l = &sync.Mutex{}
		s.locks[k.String()] = l
	}
	return l
}

// Load returns the watermark for key, or (nil, nil) if none has been saved
// yet. A corrupt on-disk file is reported as an error; treating it as a
// lost watermark is the caller's choice (§forgejo/state/lossiness).
func (s *Store) Load(k Key) (*Watermark, error) {
	l := s.lockFor(k)
	l.Lock()
	defer l.Unlock()
	return s.loadLocked(k)
}

// loadLocked is Load without taking the per-key lock; the caller must
// hold it (e.g. via WithKeyLock).
func (s *Store) loadLocked(k Key) (*Watermark, error) {
	data, err := os.ReadFile(s.slotFile(k))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read watermark %s: %w", k, err)
	}
	var w Watermark
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse watermark %s: %w", k, err)
	}
	return &w, nil
}

// Save atomically writes the watermark for key: the JSON is written to a
// temporary file in the store directory and renamed over the destination,
// so a reader never observes a torn or partially written watermark
// (§forgejo/state/storage).
func (s *Store) Save(k Key, w Watermark) error {
	l := s.lockFor(k)
	l.Lock()
	defer l.Unlock()
	return s.saveLocked(k, w)
}

// saveLocked is Save without taking the per-key lock; the caller must
// hold it (e.g. via WithKeyLock).
func (s *Store) saveLocked(k Key, w Watermark) error {
	data, err := json.Marshal(w)
	if err != nil {
		return fmt.Errorf("marshal watermark %s: %w", k, err)
	}

	tmp, err := os.CreateTemp(s.dir, "."+k.fileName()+".tmp")
	if err != nil {
		return fmt.Errorf("create temp file for watermark %s: %w", k, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed; cleans up on failure

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write watermark %s: %w", k, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close watermark %s: %w", k, err)
	}
	if err := os.Rename(tmpName, s.slotFile(k)); err != nil {
		return fmt.Errorf("replace watermark %s: %w", k, err)
	}
	return nil
}
