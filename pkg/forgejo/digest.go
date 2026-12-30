package forgejo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// digestMemberLabels are the kind and landing labels the digest folds
// for a forest member: the labels that change what a decompose re-run
// could act on — a member becoming a human task, a sync grouping, or
// moving between the solo and landing-set merge opt-ins
// (§forgejo/decisions/actionable-state-digest). Other labels a member
// carries are not folded: they change what a work item looks like, not
// what the plan can do with it.
var digestMemberLabels = []string{
	LabelIdeation,
	LabelOutcome,
	LabelSync,
	LabelHumanTask,
	LabelAgenticAutoMerge,
	LabelAgenticSyncMerge,
}

// forestObservation is what one fold of a forest reports: its
// actionable-state digest, the sub-digest per component present in the
// fold, and the reviewer's standing verdict beside them — the one fact
// the fold reads of a tracker and states without folding, because both
// roles move the verdict labels and folding either would wake one role
// out of the forest it had just answered
// (§forgejo/decisions/actionable-state-digest, maitred#302).
type forestObservation struct {
	digest     string
	parts      map[string]string
	unapproved bool
	// approved states that an open tracker of the forest stands under
	// the approval, outranking a rejection standing beside it; members
	// lists the forest's member rows as this fold read them. Together
	// they are what a landed `forest-review` stamps into the slot's
	// coverage record: the members the read covered, stated only while
	// an approval stands (§forgejo/state/forest-digest, maitred#332).
	approved bool
	members  []string
}

// observeForest folds one forest and reports what the fold knows: its
// actionable-state digest — a hex SHA-256 over exactly the facts a
// decompose re-run could act on, so the same state always yields a
// byte-identical digest and a change to any folded fact moves it
// (§forgejo/decisions/actionable-state-digest) — the sub-digest per
// component present in the fold (the decompose declaration's component
// set, read through foldComponents), and whether an open tracker of the
// forest stands under the reviewer's rejection. The gate carries all
// three: naming which component moved between two observations needs the
// per-component baseline — a changed overall digest alone says only that
// something moved — and a verdict is a standing rather than a movement,
// so it can answer for a forest whose digest has not moved
// (§forgejo/decisions/actionable-state-digest, maitred#209,
// maitred#302).
//
// The forest is named by its ideation root and read through the issues
// the root blocks: isTracker's reading of those rows — the outcome label
// without ideation — names the forest's trackers, the rest its members,
// so the digest and the decision code cannot disagree about what a row
// is. Folded in are the root's state, labels and body; every member's
// state and kind/landing labels; the state of every blocker of every
// member — read through
// IssueDependencies so blockers outside the forest are included,
// because a member becoming implementable when an unrelated issue
// closes is exactly what should be allowed to change the plan; and
// comments on the root, the trackers and the members whose author is
// neither the engine's own account (engineAccount) nor the configured
// decomposer identity (decomposerIdentity,
// §forgejo/config/decomposer-identity): the operator's comment must be
// a trigger, not a side effect. Deliberately excluded, because each
// would re-trigger the run that wrote it, are the trackers' bodies
// (which carry the current-state block the engine rewrites every run),
// the trackers' updated_at, members' bodies, and any comment authored
// by the decomposer identity or the engine's own account. The two verdict
// labels a forest reviewer writes on a tracker are excluded the same way
// and read differently: the fold states the standing of
// `unapproved-forest` beside the digest — of an open tracker alone, and
// nowhere `approved-forest` stands — and folds the movement of neither
// label, because the reviewer attaches them and the curation run strips
// them: presence, not movement, is the rule
// (§forgejo/decisions/actionable-state-digest, maitred#302). The
// engine's own account is required: unlike the optional decomposer
// identity, an unset one folds the engine's own report comments, so the
// digest moves on every sweep and each run re-triggers the run that wrote
// it once dispatch is gated on it. An empty comment author is never
// treated as an unset identity.
//
// A failed read is an error, not an omission: no digest is reported
// rather than a partial one, and the caller decides what a missing
// digest means. The digest reads no timestamp of a folded issue and
// makes no call beyond the blocks listing, the members' dependencies
// and the comments of the root, trackers and members.
//
// The fold reads the graph the way the drawing reads it, paying the
// admission test the drawing's three readers pay (§forgejo/webhook/repository-roles,
// §forgejo/reconciliation/the-tracker-block): a row, a blocker or a comment a
// blocking edge reaches in a repository no maitred role names folds nowhere,
// so an edge leaving the roles cannot make the gate decide on rows the chart
// neither draws nor publishes. The root's own repository is admitted by the
// walk that found the root, as every other reader admits it. An unknown
// scope fails the fold at the first
// fact beyond the root's own repository, the way it fails the drawing
// (§forgejo/webhook/the-scope-cache).
func (e *Engine) observeForest(root *Issue, engineAccount, decomposerIdentity string) (*forestObservation, error) {
	f, err := e.forestFold(root, engineAccount, decomposerIdentity)
	if err != nil {
		return nil, err
	}
	return &forestObservation{
		digest:     f.sum(),
		parts:      f.componentSums(),
		unapproved: f.unapproved(),
		approved:   f.verdictApproved,
		members:    f.memberRefs(),
	}, nil
}

// forestFold reads the forest and folds its actionable facts.
func (e *Engine) forestFold(root *Issue, engineAccount, decomposerIdentity string) (*fold, error) {
	if root == nil {
		return nil, fmt.Errorf("forgejo: forest digest: no root given")
	}
	if engineAccount == "" {
		return nil, fmt.Errorf("forgejo: forest digest: no engine account given")
	}
	f := &fold{}
	rootRef := forestRef(root.Repository, root.Number)
	f.fact("root", rootRef, "state", root.State)
	for _, label := range root.Labels {
		f.fact("root", rootRef, "label", label)
	}
	f.fact("root", rootRef, "body", root.Body)
	if err := foldComments(f, e.api, rootRef, root.Repository, root.Number, engineAccount, decomposerIdentity); err != nil {
		return nil, err
	}

	rootOwner, rootName := splitRepo(root.Repository)
	blocked, err := e.api.IssueBlocks(rootOwner, rootName, root.Number)
	if err != nil {
		return nil, fmt.Errorf("forgejo: forest digest: issues root %s blocks: %w", rootRef, err)
	}

	// The root's blocks are the forest: isTracker rows are its trackers,
	// the rest its members. A row that lists no repository lives where
	// the root does — the blocks listing is the root's own relation.
	blockers := map[string]string{}
	for _, b := range blocked {
		repo := b.Repository
		if repo == "" {
			repo = root.Repository
		}
		// A blocking edge names its far end, so which repositories the fold
		// reads is forge data: a row no maitred role admits contributes no
		// fact, and nothing of it is read — neither its comments nor its own
		// blockers (§forgejo/webhook/repository-roles).
		admits, err := e.remitAdmits(repo, root.Repository)
		if err != nil {
			return nil, fmt.Errorf("forgejo: forest digest: scope of %s: %w", repo, err)
		}
		if !admits {
			e.log.Debug("digest omits a row in a repository no maitred role names",
				"row", forestRef(repo, b.Number))
			continue
		}
		ref := forestRef(repo, b.Number)
		kind := "member"
		tracker := isTracker(&b)
		if tracker {
			kind = "tracker"
		} else {
			// A member row is recorded for the coverage record beside
			// its facts: which issues the forest holds, as this read of
			// the graph saw them. forestMemberRow states the test, and the
			// outcomes view weighs a standing approval against the same set
			// (§forgejo/state/forest-digest, maitred#332, maitred#336).
			if forestMemberRow(&b) {
				f.member(ref)
			}
		}
		// Every forest row contributes its state: a closed tracker ends
		// the forest and a closed member is done, either of which is
		// plainly actionable.
		f.fact(kind, ref, "state", b.State)
		if tracker {
			// A tracker contributes nothing folded beyond its state: its
			// blockers say nothing about what the plan can do next, and its
			// body — the current-state block the engine rewrites every run —
			// and its updated_at fold nowhere. The one thing the fold reads
			// of a tracker is the reviewer's verdict, stated beside the
			// digest and folded in neither direction: the reviewer attaches
			// these two labels and the curation run strips them with every
			// update, so folding either would wake one role out of the forest
			// it had just answered. It is read of an open tracker alone, the
			// way every other reading of the verdict reads it: the row that
			// could change a verdict holds a closed tracker off, so a
			// rejection standing on one would pace the forest with no row
			// left that could end it
			// (§forgejo/decisions/actionable-state-digest,
			// §forgejo/decisions/transition-table, maitred#302).
			if b.State == "open" {
				if hasLabel(&b, LabelApprovedForest) {
					f.verdictApproved = true
				}
				if hasLabel(&b, LabelUnapprovedForest) {
					f.verdictRejected = true
				}
			}
		} else {
			// A member adds its kind/landing labels and the state of every
			// blocker it has, read through IssueDependencies so blockers
			// outside the forest are included.
			for _, label := range digestMemberLabels {
				if hasLabel(&b, label) {
					f.fact(kind, ref, "label", label)
				}
			}
			owner, name := splitRepo(repo)
			deps, err := e.blockingRows(owner, name, b.Number)
			if err != nil {
				return nil, fmt.Errorf("forgejo: forest digest: blockers of %s: %w", ref, err)
			}
			for _, dep := range deps {
				depRepo := dep.Repository
				if depRepo == "" {
					depRepo = repo
				}
				// A blocker stands wherever an edge names it, so the same test
				// is asked of it, continued by the walk that reached it — the
				// one that entered this row's repository: a state change in a
				// repository no role names is no fact the gate may decide on
				// (§forgejo/webhook/repository-roles).
				admits, err := e.remitAdmits(depRepo, repo)
				if err != nil {
					return nil, fmt.Errorf("forgejo: forest digest: scope of %s: %w", depRepo, err)
				}
				if !admits {
					e.log.Debug("digest omits a blocker in a repository no maitred role names",
						"blocker", forestRef(depRepo, dep.Number))
					continue
				}
				// Blockers fold by key alone: the same issue blocking
				// two members is one fact, and the first listing to name
				// it states its state — one snapshot cannot state two
				// states for one issue.
				key := forestRef(depRepo, dep.Number)
				if _, ok := blockers[key]; !ok {
					blockers[key] = dep.State
				}
			}
		}
		if err := foldComments(f, e.api, ref, repo, b.Number, engineAccount, decomposerIdentity); err != nil {
			return nil, err
		}
	}
	for ref, state := range blockers {
		f.fact("blocker", ref, "state", state)
	}
	return f, nil
}

// foldComments folds the comments on one forest issue that are not the
// engine's own side effect, the exclusion being commentCountsAsInput's
// (§forgejo/decisions/actionable-state-digest, maitred#262).
func foldComments(f *fold, api API, ref, repo string, number int, engineAccount, decomposerIdentity string) error {
	owner, name := splitRepo(repo)
	comments, err := api.ListIssueComments(owner, name, number)
	if err != nil {
		return fmt.Errorf("forgejo: forest digest: comments on %s: %w", ref, err)
	}
	for _, c := range comments {
		if !commentCountsAsInput(c.Author, engineAccount, decomposerIdentity) {
			continue
		}
		f.fact("comment", ref, "author", c.Author, "body", c.Body)
	}
	return nil
}

// commentCountsAsInput reports whether a comment authored by author is
// an input, and with it the one statement of whose comments are: any
// author the declaration does not exclude counts — a human, or any other
// account the operator runs — and the two it does are the account
// engine_account names and the configured decomposer identity
// (§forgejo/config/engine-account, §forgejo/config/decomposer-identity,
// maitred#262). It is a self-trigger guard, not an authorisation
// test: a comment surviving it says a fact moved, not that its sender
// may commission work. Three readers apply it and none keeps a test of
// its own — the forest's fold of a thread, `reassess`'s fold of its
// declared comment input, and the `reassess` predicate of a delivery's
// sender. An unset identity excludes nothing, as every guard reading a
// declared identity behaves; an empty author is never taken for an unset
// identity, so only an identity's own login is excluded
// (§forgejo/decisions/actionable-state-digest).
func commentCountsAsInput(author, engineAccount, decomposerIdentity string) bool {
	if author == "" {
		return true
	}
	return author != engineAccount && author != decomposerIdentity
}

// forestRef is one issue's identity as this package writes it: its
// repository and number, the form the digest keys on and the form a log
// line names.
func forestRef(repo string, number int) string {
	return repo + "#" + strconv.Itoa(number)
}

// fold collects the digest's facts and hashes them. Each fact is a
// length-prefixed concatenation of its parts, so no fact's text can be
// mistaken for another's structure; folding sorts the facts before
// hashing, which is what makes the digest order-insensitive
// (§forgejo/decisions/actionable-state-digest). Each fact also records
// the component it folds for — its first part — so the fold can be
// summed per component without a second read.
type fold struct {
	facts []foldedFact
	// members collects the references of the forest rows that are
	// neither the root nor a tracker — the forest's members as this
	// fold read them, for the coverage record a landed read stamps
	// (§forgejo/state/forest-digest, maitred#332).
	members map[string]bool
	// Which of the two verdict labels stands on an open tracker of the
	// forest. Neither folds; both are read, because one settles the
	// other (§forgejo/decisions/actionable-state-digest,
	// maitred#302).
	verdictApproved bool
	verdictRejected bool
}

// member records one forest row as a member of the forest this fold
// read, in a set so a listing that names a row twice stamps one
// coverage entry for it (§forgejo/state/forest-digest, maitred#332).
func (f *fold) member(ref string) {
	if f.members == nil {
		f.members = map[string]bool{}
	}
	f.members[ref] = true
}

// memberRefs returns the collected member references in sorted order,
// so the coverage record a read stamps says the same set however the
// listing arrived (§forgejo/state/forest-digest, maitred#332).
func (f *fold) memberRefs() []string {
	if len(f.members) == 0 {
		return nil
	}
	refs := make([]string, 0, len(f.members))
	for ref := range f.members {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	return refs
}

// unapproved is the verdict the fold reports: an open tracker of the
// forest carries the reviewer's rejection and no tracker carries the
// approval — verdictStanding's answer for the two labels as this fold
// read them (§forgejo/decisions/transition-table, maitred#302).
func (f *fold) unapproved() bool {
	_, rejected := verdictStanding(f.verdictApproved, f.verdictRejected)
	return rejected
}

// forestMemberRow states which rows of a root's blocks listing are members
// of the forest: a row is one while it stands open, is no delivery, and is
// no tracker. A closed row waits for nothing and a pull request is a
// delivery rather than a member, so naming either as one would owe the
// forest a read for work nobody is waiting on, and a row closed at the read
// and reopened later would stand covered by a verdict that never saw it
// (§forgejo/state/forest-digest, maitred#332, maitred#336). The
// fold stamps the coverage record from exactly these rows and the outcomes
// view weighs a standing approval against them, so "who the verdict was
// written about" is written down once
// (§forgejo/observability/the-outcomes-view, maitred#333).
func forestMemberRow(row *Issue) bool {
	return row.State == "open" && !row.IsPull && !isTracker(row)
}

// verdictStanding is the precedence a forest's two verdict labels stand
// by, stated once for both readers of a verdict: the fold beside the
// digest, and the approval gate's one blocks listing on the paths that
// pay no fold. The approval outranks a rejection standing beside it
// because it is the stable state — the one in which neither curation nor
// review asks — and both verdicts standing at once is a reviewer having
// read the forest the rejection asked for while the stale label stood
// (§forgejo/decisions/transition-table, §forgejo/decisions/actionable-
// state-digest, maitred#302, maitred#332).
func verdictStanding(approved, unapproved bool) (standing, rejected bool) {
	return approved, unapproved && !approved
}

// foldedFact is one fact: its component and its encoded text.
type foldedFact struct {
	component string
	encoded   string
}

// fact adds one folded fact, e.g. ("member", "o/r#7", "state", "open");
// the first part names the component it folds for.
func (f *fold) fact(parts ...string) {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(strconv.Itoa(len(p)))
		b.WriteByte(':')
		b.WriteString(p)
		b.WriteByte('|')
	}
	f.facts = append(f.facts, foldedFact{component: parts[0], encoded: b.String()})
}

// sum is the hex SHA-256 over the sorted facts.
func (f *fold) sum() string {
	return hashFacts(f.facts)
}

// componentSums is the same hash taken component by component: only the
// components with facts stand in the result, so a component appearing or
// disappearing shows as a sub-digest appearing or disappearing
// (§forgejo/decisions/actionable-state-digest). The components are the
// `decompose` declaration's set, drawn through foldComponents so no
// list lives beside the fold.
func (f *fold) componentSums() map[string]string {
	parts := make(map[string]string, len(foldComponents()))
	for _, component := range foldComponents() {
		var facts []foldedFact
		for _, fact := range f.facts {
			if fact.component == component.key {
				facts = append(facts, fact)
			}
		}
		if len(facts) == 0 {
			continue
		}
		parts[component.key] = hashFacts(facts)
	}
	return parts
}

// hashFacts is the fold's hash loop, shared by the overall sum and the
// per-component sub-digests: the hex SHA-256 over the facts' encoded
// text in sorted order — the sort is what makes every one of the
// digest's readings order-insensitive.
func hashFacts(facts []foldedFact) string {
	encoded := make([]string, 0, len(facts))
	for _, fact := range facts {
		encoded = append(encoded, fact.encoded)
	}
	sort.Strings(encoded)
	h := sha256.New()
	for _, fact := range encoded {
		fmt.Fprintln(h, fact)
	}
	return hex.EncodeToString(h.Sum(nil))
}
