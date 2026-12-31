package forgejo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// AllActions lists every action the decision function references
// (§forgejo/config/validation): the config must cover each of them.
// The retired `review` and `re-review` singletons are absent: reviews
// are configured as the ordered lens list below, and a config that
// still names either singleton fails the unknown-action check — the
// loud half of the config-before-binary change
// (§forgejo/config/review-lenses, §forgejo/config/validation).
var AllActions = []Action{
	ActionImplement,
	ActionReassess,
	ActionFixFeedback,
	ActionMergeOrWait,
	ActionRebase,
	ActionDecompose,
	ActionWrapUp,
	ActionTeardownForest,
	ActionForestReview,
	ActionSync,
}

// ConfigEnvVar is the environment variable that locates the engine
// config (§forgejo/config/loading).
const ConfigEnvVar = "MAITRED_FORGEJOENG_DIR"

// DefaultConfigPath is the engine config location when ConfigEnvVar is
// unset (§forgejo/config/loading).
const DefaultConfigPath = "/etc/maitred/forgejoeng.yaml"

// DefaultStaleMergeThreshold is the age at which an approved, mergeable
// and still-unmerged pull request delivering a landing-labelled forest
// member becomes the stale agentic merge warning of the outcomes view:
// one hour, the bound a deployment that has said nothing about it lives
// under (§forgejo/observability/the-outcomes-view).
const DefaultStaleMergeThreshold = time.Hour

// ReviewLens is one configured review lens: the identity whose approval
// the gates count, with the canned prompt that dispatches a review from
// it (§forgejo/config/review-lenses). It declares exactly one name — the
// forge login — which is both what the decisions compare against and
// what the dispatched task is named by
// (§forgejo/config/identity-collapse).
type ReviewLens struct {
	// Identity is the Forgejo login the lens reviews as; the decision
	// function compares it against review authors to decide which
	// lenses still owe a verdict (§forgejo/decisions/review-lenses). It
	// is also the name the lens's task runs as, so the verdict a gate
	// counts and the work it counts are named by one field
	// (§forgejo/config/identity-collapse).
	Identity string `yaml:"identity"`
	// Prompt is the canned prompt template, the hotelier task
	// invocation, shaped exactly like an action's (§forgejo/config/canned-prompts).
	Prompt string `yaml:"prompt"`
	// Timeout is how long the lens task may run.
	Timeout time.Duration `yaml:"timeout"`
}

// PromptConfig is the canned prompt for one action
// (§forgejo/config/canned-prompts).
type PromptConfig struct {
	// Prompt is the canned prompt template: the hotelier task invocation
	// plus its pre-flight checks.
	Prompt string `yaml:"prompt"`
	// Identity is the Forgejo login the task runs as. It travels to the
	// queue system as the task's persona name, so the actor named on the
	// work is the login itself (§forgejo/config/identity-collapse).
	Identity string `yaml:"identity"`
	// Timeout is how long the task may run.
	Timeout time.Duration `yaml:"timeout"`
}

// Config is the engine's configuration: canned prompts plus the scalar
// keys (§forgejo/config/canned-prompts, §forgejo/config/decomposer-identity,
// §forgejo/config/implementer-identity). Its key set is exact: a key the
// binary does not declare is a load failure naming that key
// (§forgejo/config/identity-collapse).
type Config struct {
	// Org is the organisation whose role-holding repositories the
	// engine tracks (§forgejo/webhook/repository-roles).
	Org string `yaml:"org"`
	// ReconcileInterval is how often the reconciliation sweep runs
	// (§forgejo/reconciliation/scheduling).
	ReconcileInterval time.Duration `yaml:"reconcile_interval"`
	// StaleMergeThreshold is how long an approved, mergeable pull request
	// delivering a landing-labelled forest member may stand unmerged
	// before the outcomes view says the forest is waiting on a human
	// (§forgejo/observability/the-outcomes-view). Optional: unset is
	// DefaultStaleMergeThreshold, never zero — an unset bound would make
	// every approved head stale the instant it was approved. A negative
	// value is a load error, not a silently defaulted one
	// (§forgejo/config/validation).
	StaleMergeThreshold time.Duration `yaml:"stale_merge_threshold"`
	// DecomposerIdentity names the Forgejo identity that performs
	// decomposition — the author of forest members
	// (§forgejo/config/decomposer-identity). Optional: retained as the
	// operator's declaration of who composes forests; unset is never a load
	// error. The engine reads it as an author, not as a gate over a member:
	// the author guard on a comment at a forest's carrier
	// (§forgejo/decisions/loop-prevention, maitred#147) and the
	// digest's exclusion of the composer's own report
	// (§forgejo/decisions/actionable-state-digest). What gates a member is
	// still the forest-seeding label, and issue authorship gates nothing
	// (maitred#135). Where it is set it must name the login the
	// decompose entry dispatches under, or that report is filed under an
	// author the digest counts (§forgejo/config/decomposer-identity,
	// maitred#330).
	DecomposerIdentity string `yaml:"decomposer_identity"`
	// ImplementerIdentity names the Forgejo identity that implements
	// work and fixes review feedback (§forgejo/config/implementer-identity).
	// Optional: when set, the fix-feedback ownership gate holds the
	// action off on PRs authored by anyone else; when unset the gate
	// is inert and fix-feedback dispatches as before
	// (§forgejo/decisions/loop-prevention, maitred#143). Unset is
	// never a load error.
	ImplementerIdentity string `yaml:"implementer_identity"`
	// ForestReviewerIdentity names the Forgejo identity that reviews
	// forests: the forest-review row dispatches under it, and is inert
	// when it is unset (§forgejo/config/forest-reviewer-identity).
	// Optional: unset is never a load error.
	ForestReviewerIdentity string `yaml:"forest_reviewer_identity"`
	// EngineAccount names the Forgejo login of the engine's own account
	// — the identity its reads and direct writes are authored as
	// (§forgejo/config/engine-account). Required: the digest gate needs
	// it to tell the engine's own comments from a human's, and an unset
	// one would fold the engine's own report comments, move the digest
	// every sweep and re-trigger the run that wrote them — so the
	// digest refuses to read a forest without it
	// (§forgejo/decisions/actionable-state-digest, maitred#209).
	// Unset is a load error, never a silently inert gate.
	EngineAccount string `yaml:"engine_account"`
	// TrackerTimezone names the zone the tracker's current-state block
	// is stamped in — both its `Last revisited by maître d' engine:` line
	// and a closed member's `closed` line — spelled as an IANA name such as
	// "UTC" (§forgejo/config/tracker-chart). Unset means UTC; a name
	// that will not load is a load error (§forgejo/config/validation),
	// so a running engine never stamps in a zone nobody configured
	// without saying so.
	TrackerTimezone string `yaml:"tracker_timezone"`
	// MermaidMaxSourceCharacters is the ceiling past which a rendered
	// chart collapses to one node per repository
	// (§forgejo/renderer/collapsing, §forgejo/config/tracker-chart).
	// Unset — or zero, which YAML gives no other shape — means
	// DefaultMermaidMaxSourceCharacters; a negative ceiling is a load
	// error, since a ceiling below zero fits no graph at all.
	MermaidMaxSourceCharacters int `yaml:"mermaid_max_source_characters"`
	// Actions maps each action the decision function references to its
	// canned prompt.
	Actions map[string]PromptConfig `yaml:"actions"`
	// Reviews is the ordered list of review lenses (§forgejo/config/review-lenses).
	// It replaces the retired `review` and `re-review` singletons;
	// extending or contracting the chain is a config edit. At least one
	// lens is required (§forgejo/config/validation).
	Reviews []ReviewLens `yaml:"reviews"`
}

// DefaultMermaidMaxSourceCharacters is the ceiling a config that says nothing
// gives the renderer. It is the length the forge's own Mermaid renderer draws
// by default (Gitea's `MERMAID_MAX_SOURCE_CHARACTERS`, which Forgejo inherits:
// https://github.com/go-gitea/gitea/blob/main/modules/setting/markup.go), so
// the collapse threshold is never worth more than what the forge will actually
// draw — a chart past the forge's own ceiling renders as text
// (§forgejo/config/tracker-chart).
const DefaultMermaidMaxSourceCharacters = 50000

// ChartLocation is the zone the tracker's current-state block is stamped in,
// UTC when the config names none (§forgejo/config/tracker-chart). It assumes a
// config that came through Load, whose Validate rejects a name the system
// cannot load (§forgejo/config/validation), so the sweep never has to answer
// that question. A Config assembled by hand and never validated is answered
// with UTC — what an unset key means — rather than with a zone guessed at.
func (c *Config) ChartLocation() *time.Location {
	if c.TrackerTimezone == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(c.TrackerTimezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// ChartCeiling is the character ceiling the renderer collapses past, the
// default when the config names none (§forgejo/config/tracker-chart).
func (c *Config) ChartCeiling() int {
	if c.MermaidMaxSourceCharacters <= 0 {
		return DefaultMermaidMaxSourceCharacters
	}
	return c.MermaidMaxSourceCharacters
}

// Placeholders are the values the engine fills into a prompt template at
// dispatch time, from the event and the re-fetched state
// (§forgejo/config/placeholders).
type Placeholders struct {
	// Repo is the affected repository's "owner/repo" full name.
	Repo string
	// Kind is "issue" or "pr".
	Kind string
	// Number is the issue or pull request number.
	Number int
	// IssueURL is the issue's html_url (empty for PR dispatches).
	IssueURL string
	// PRURL is the pull request's html_url (empty for issue dispatches).
	PRURL string
	// Sender is the login of the user who caused the event.
	Sender string
	// Action is the dispatched action's name.
	Action string
}

// Render fills the prompt template's placeholders and returns the canned
// prompt (§forgejo/config/placeholders).
func (pc *PromptConfig) Render(p Placeholders) (string, error) {
	tmpl, err := template.New("prompt").Parse(pc.Prompt)
	if err != nil {
		return "", fmt.Errorf("invalid prompt template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, p); err != nil {
		return "", fmt.Errorf("invalid prompt template: %w", err)
	}
	return buf.String(), nil
}

// PromptFor returns the canned prompt config for action
// (§forgejo/config/canned-prompts).
func (c *Config) PromptFor(a Action) (*PromptConfig, error) {
	pc, ok := c.Actions[string(a)]
	if !ok {
		return nil, fmt.Errorf("no canned prompt configured for action %q", a)
	}
	return &pc, nil
}

// staleMergeThreshold is the bound the outcomes view's stale agentic
// merge warning applies: the configured one where the config names it,
// DefaultStaleMergeThreshold where it does not — including the zero a
// directory merge leaves when no file named the key
// (§forgejo/observability/the-outcomes-view).
func (c *Config) staleMergeThreshold() time.Duration {
	if c.StaleMergeThreshold <= 0 {
		return DefaultStaleMergeThreshold
	}
	return c.StaleMergeThreshold
}

// Validate checks the config at load time — mirroring the trigger
// Validate(): a missing prompt, an unparseable template, or an unknown
// placeholder is a load error, never a runtime surprise
// (§forgejo/config/validation).
func (c *Config) Validate() error {
	if c.Org == "" {
		return fmt.Errorf("org is required")
	}
	if c.EngineAccount == "" {
		return fmt.Errorf("engine_account is required: the digest gate cannot tell the engine's own comments from a human's without it (§forgejo/config/engine-account)")
	}
	if err := c.validateEngineAccount(); err != nil {
		return err
	}
	if c.ReconcileInterval <= 0 {
		return fmt.Errorf("reconcile_interval must be positive")
	}
	if c.StaleMergeThreshold < 0 {
		return fmt.Errorf("stale_merge_threshold must not be negative; leave it unset for the %s default", DefaultStaleMergeThreshold)
	}
	if c.TrackerTimezone != "" {
		if _, err := time.LoadLocation(c.TrackerTimezone); err != nil {
			return fmt.Errorf("tracker_timezone %q is not a zone the engine can load: %w", c.TrackerTimezone, err)
		}
	}
	if c.MermaidMaxSourceCharacters < 0 {
		return fmt.Errorf("mermaid_max_source_characters must be positive when set, got %d", c.MermaidMaxSourceCharacters)
	}
	for _, a := range AllActions {
		pc, ok := c.Actions[string(a)]
		if !ok {
			return fmt.Errorf("action %q: no canned prompt configured: %w", a, ErrActionSetMismatch)
		}
		if pc.Prompt == "" {
			return fmt.Errorf("action %q: prompt is required", a)
		}
		if pc.Identity == "" {
			return fmt.Errorf("action %q: identity is required", a)
		}
		if pc.Timeout <= 0 {
			return fmt.Errorf("action %q: timeout must be positive", a)
		}
		// Execute against a zero Placeholders: this catches templates
		// that do not parse and placeholders that are not in the
		// placeholder table (a struct field reference that does not
		// exist fails at execution).
		if _, err := pc.Render(Placeholders{}); err != nil {
			return fmt.Errorf("action %q: %w", a, err)
		}
	}
	for name := range c.Actions {
		if !isKnownAction(name) {
			return fmt.Errorf("unknown action %q: the decision function does not dispatch it: %w", name, ErrActionSetMismatch)
		}
	}
	if err := c.validateDecomposerIdentity(); err != nil {
		return err
	}
	if err := c.validateReviewLenses(); err != nil {
		return err
	}
	return nil
}

// validateDecomposerIdentity is the load-time half of the fan-out cap's
// refusal report: the run files that record on the forest's tracker under
// the login its dispatch runs as, while the actionable-state digest that
// gates the forest excludes only the engine's own account and
// `decomposer_identity`. A deployment spelling the pair apart therefore
// files every refusal under an author the digest counts, moving the
// digest, waking the forest the refusal refused and re-firing the filing
// run each interval. Two keys held equal by convention alone are a fact
// about the deployment rather than the schema, so the comparison is
// load-time or it is nothing
// (§forgejo/config/decomposer-identity, §forgejo/decisions/transition-table,
// §forgejo/decisions/actionable-state-digest). An unset key declares no
// composer for its dispatch to contradict, so the key stays optional. The
// comparison is exact and case-sensitive, the rule the digest's own
// exclusion applies: a pair differing only in case is a divergence
// (§forgejo/config/decomposer-identity).
func (c *Config) validateDecomposerIdentity() error {
	if c.DecomposerIdentity == "" {
		return nil
	}
	// The entry's presence and its declared identity are the checks over
	// AllActions above, so only a divergent login reaches the comparison.
	if identity := c.Actions[string(ActionDecompose)].Identity; identity != c.DecomposerIdentity {
		return fmt.Errorf("decomposer_identity %q is not the action %q identity %q: the composer's report must be authored by the login the forest's digest excludes, so the key and the dispatch that files it must name one account (§forgejo/config/decomposer-identity)", c.DecomposerIdentity, ActionDecompose, identity)
	}
	return nil
}

// validateReviewLenses checks the lens list: at least one lens, each
// lens complete (its declared identity, a prompt, a positive timeout),
// each lens's prompt parseable with only known placeholders, no
// duplicate identity, and no lens sharing a login with an actor the
// config declares (§forgejo/config/review-lenses,
// §forgejo/config/identity-collapse, §forgejo/config/validation).
func (c *Config) validateReviewLenses() error {
	if len(c.Reviews) == 0 {
		return fmt.Errorf("reviews: at least one review lens is required: %w", ErrActionSetMismatch)
	}
	actors := c.actorIdentities()
	seen := map[string]bool{}
	for i, lens := range c.Reviews {
		if lens.Identity == "" {
			return fmt.Errorf("reviews[%d]: identity is required", i)
		}
		if seen[lens.Identity] {
			return fmt.Errorf("reviews: duplicate lens identity %q", lens.Identity)
		}
		seen[lens.Identity] = true
		// One declared name is both the login a decision compares a
		// review author against and the persona the task is materialised
		// with, so a lens that names an actor's login would let that
		// account satisfy a gate whose whole purpose is somebody else's
		// verdict. The rule is load-time or it is nothing
		// (§forgejo/config/identity-collapse).
		if actors[lens.Identity] {
			return fmt.Errorf("reviews: lens identity %q is also declared as an actor: the lens that reviews must not be the account whose work it reviews", lens.Identity)
		}
		if lens.Prompt == "" {
			return fmt.Errorf("reviews %q: prompt is required", lens.Identity)
		}
		if lens.Timeout <= 0 {
			return fmt.Errorf("reviews %q: timeout must be positive", lens.Identity)
		}
		if _, err := (&PromptConfig{Prompt: lens.Prompt}).Render(Placeholders{}); err != nil {
			return fmt.Errorf("reviews %q: %w", lens.Identity, err)
		}
	}
	return nil
}

// validateEngineAccount is the load-time half of the two guards that read an
// event's sender: `engine_account` names one account and nothing else, so a
// config that also declares that login as an actor or a lens is refused rather
// than trusted with a guard whose premise is a coincidence. §forgejo/config/engine-account
// states the rule and why load time is the only place it can be established
// (§forgejo/config/identity-collapse, §forgejo/decisions/loop-prevention).
func (c *Config) validateEngineAccount() error {
	if c.actorIdentities()[c.EngineAccount] {
		return fmt.Errorf("engine_account %q is also declared as an actor: the guards that read a delivery's sender would hold that account's own work off unread (§forgejo/config/identity-collapse)", c.EngineAccount)
	}
	for _, lens := range c.Reviews {
		if lens.Identity == c.EngineAccount {
			return fmt.Errorf("engine_account %q is also a review lens identity: the guards that read a delivery's sender would hold that account's own work off unread (§forgejo/config/identity-collapse)", c.EngineAccount)
		}
	}
	return nil
}

// actorIdentities is the set of logins the config declares as actors:
// the three scalar identities and every entry's declared login
// (§forgejo/config/identity-collapse, §forgejo/config/review-lenses).
// The composer's key is the pair's declaration side: no config that loads
// has it name a login the `decompose` entry's identity does not also name
// (validateDecomposerIdentity refuses that), so the limb's work is which
// refusal is reported first — validateEngineAccount reads this set before
// that comparison — and it stays because §forgejo/config/review-lenses
// enumerates the key among the actor logins.
func (c *Config) actorIdentities() map[string]bool {
	actors := map[string]bool{}
	if c.DecomposerIdentity != "" {
		actors[c.DecomposerIdentity] = true
	}
	if c.ImplementerIdentity != "" {
		actors[c.ImplementerIdentity] = true
	}
	if c.ForestReviewerIdentity != "" {
		actors[c.ForestReviewerIdentity] = true
	}
	for _, pc := range c.Actions {
		if pc.Identity != "" {
			actors[pc.Identity] = true
		}
	}
	return actors
}

// isKnownAction reports whether name is one of the decision function's
// actions (§forgejo/config/validation).
func isKnownAction(name string) bool {
	for _, a := range AllActions {
		if string(a) == name {
			return true
		}
	}
	return false
}

// The load-time causes, typed so a surface can name which one it is
// looking at instead of re-reading a sentence (§forgejo/observability/why-the-engine-is-off).
var (
	// ErrConfigNotFound means no engine config exists at the given
	// location. It wraps fs.ErrNotExist so errors.Is matches either
	// sentinel, and it is the one definition of "nothing is configured
	// here" (§forgejo/config/loading).
	ErrConfigNotFound = fmt.Errorf("engine config not found: %w", fs.ErrNotExist)
	// ErrConfigUnreadable means something is at the location but the
	// engine cannot make a config out of it: a path it cannot stat,
	// read, or parse (§forgejo/config/loading).
	ErrConfigUnreadable = errors.New("config unreadable")
	// ErrActionSetMismatch means the config and the binary disagree
	// about the config's key set, in either direction: an action the
	// other side does not have, or a key the running binary does not
	// declare at all. Either is the signature of half a
	// config-and-binary change having landed
	// (§forgejo/config/validation, §forgejo/config/identity-collapse).
	ErrActionSetMismatch = errors.New("config and binary disagree")
)

// LoadConfig loads the engine config from path — a single file, or a
// directory of .yaml/.yml files merged in sorted order — and validates
// it (§forgejo/config/loading, §forgejo/config/validation). Every way it
// fails is recognisable with errors.Is: ErrConfigNotFound when nothing
// is at path, ErrConfigUnreadable when the path or its contents cannot
// be read, ErrActionSetMismatch when the config and the binary disagree
// about the config's key set — a missing or unknown action, or a key the
// binary does not declare.
func LoadConfig(path string) (*Config, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("stat config %q: %w", path, ErrConfigNotFound)
		}
		return nil, fmt.Errorf("stat config %q: %w: %w", path, ErrConfigUnreadable, err)
	}

	var cfg *Config
	if info.IsDir() {
		cfg, err = loadConfigDir(path)
	} else {
		cfg, err = loadConfigFile(path)
	}
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %q: %w", path, err)
	}
	return cfg, nil
}

// loadConfigFile parses a single config file, refusing any key the
// binary does not declare — above all a `persona` key, which no entry
// may declare — so a config that disagrees with the binary fails loudly
// rather than loading with a silently ignored key
// (§forgejo/config/validation, §forgejo/config/identity-collapse).
//
// The exact key set comes from the structs' own field tags: yaml's
// strict mode (KnownFields) derives it from them. Two passes over the
// same bytes keep the two load failures apart: the lenient pass owns
// everything that is not a key problem — a document that is not a
// mapping, a value of the wrong type, a duplicate key, a
// section nested somewhere the structs do not reach — and fails as
// unreadable; a document that survives it and then fails the strict pass
// is therefore carrying keys beyond the schema, which is the
// config-or-binary mismatch. A strict failure after a clean lenient one
// can only be the unknown-field kind, so the classification needs no
// parsing of the decoder's message.
func loadConfigFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w: %w", path, ErrConfigUnreadable, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w: %w", path, ErrConfigUnreadable, err)
	}
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	var check Config
	if err := strict.Decode(&check); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config %q: a key is not part of the schema this binary declares: %w: %w", path, ErrActionSetMismatch, err)
	}
	return &cfg, nil
}

// loadConfigDir parses every .yaml/.yml file in dir, in sorted order,
// and merges them: the org, the optional decomposer identity, and the
// optional implementer identity must agree, and an action may be
// defined in only one file (§forgejo/config/loading,
// §forgejo/config/validation, §forgejo/config/decomposer-identity,
// §forgejo/config/implementer-identity).
func loadConfigDir(dir string) (*Config, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read config directory %q: %w: %w", dir, ErrConfigUnreadable, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") {
			files = append(files, name)
		}
	}
	sort.Strings(files)

	merged := &Config{}
	for _, name := range files {
		path := filepath.Join(dir, name)
		cfg, err := loadConfigFile(path)
		if err != nil {
			return nil, err
		}
		if cfg.Org != "" && merged.Org != "" && cfg.Org != merged.Org {
			return nil, fmt.Errorf("config %q: org %q conflicts with %q", name, cfg.Org, merged.Org)
		}
		if cfg.Org != "" {
			merged.Org = cfg.Org
		}
		if cfg.ReconcileInterval > 0 && merged.ReconcileInterval > 0 && cfg.ReconcileInterval != merged.ReconcileInterval {
			return nil, fmt.Errorf("config %q: reconcile_interval %s conflicts with %s", name, cfg.ReconcileInterval, merged.ReconcileInterval)
		}
		if cfg.ReconcileInterval > 0 {
			merged.ReconcileInterval = cfg.ReconcileInterval
		}
		// A non-zero value carries through the merge whichever sign it
		// carries, so a negative declared here reaches Validate and is a
		// load error rather than a silently defaulted one — the outcome
		// the single-file path already gives, and the one config.md
		// promises for this key (§forgejo/config/validation).
		if cfg.StaleMergeThreshold != 0 && merged.StaleMergeThreshold != 0 && cfg.StaleMergeThreshold != merged.StaleMergeThreshold {
			return nil, fmt.Errorf("config %q: stale_merge_threshold %s conflicts with %s", name, cfg.StaleMergeThreshold, merged.StaleMergeThreshold)
		}
		if cfg.StaleMergeThreshold != 0 {
			merged.StaleMergeThreshold = cfg.StaleMergeThreshold
		}
		if cfg.DecomposerIdentity != "" && merged.DecomposerIdentity != "" && cfg.DecomposerIdentity != merged.DecomposerIdentity {
			return nil, fmt.Errorf("config %q: decomposer_identity %q conflicts with %q", name, cfg.DecomposerIdentity, merged.DecomposerIdentity)
		}
		if cfg.DecomposerIdentity != "" {
			merged.DecomposerIdentity = cfg.DecomposerIdentity
		}
		if cfg.ImplementerIdentity != "" && merged.ImplementerIdentity != "" && cfg.ImplementerIdentity != merged.ImplementerIdentity {
			return nil, fmt.Errorf("config %q: implementer_identity %q conflicts with %q", name, cfg.ImplementerIdentity, merged.ImplementerIdentity)
		}
		if cfg.ImplementerIdentity != "" {
			merged.ImplementerIdentity = cfg.ImplementerIdentity
		}
		if cfg.ForestReviewerIdentity != "" && merged.ForestReviewerIdentity != "" && cfg.ForestReviewerIdentity != merged.ForestReviewerIdentity {
			return nil, fmt.Errorf("config %q: forest_reviewer_identity %q conflicts with %q", name, cfg.ForestReviewerIdentity, merged.ForestReviewerIdentity)
		}
		if cfg.ForestReviewerIdentity != "" {
			merged.ForestReviewerIdentity = cfg.ForestReviewerIdentity
		}
		if cfg.EngineAccount != "" && merged.EngineAccount != "" && cfg.EngineAccount != merged.EngineAccount {
			return nil, fmt.Errorf("config %q: engine_account %q conflicts with %q", name, cfg.EngineAccount, merged.EngineAccount)
		}
		if cfg.EngineAccount != "" {
			merged.EngineAccount = cfg.EngineAccount
		}
		if cfg.TrackerTimezone != "" && merged.TrackerTimezone != "" && cfg.TrackerTimezone != merged.TrackerTimezone {
			return nil, fmt.Errorf("config %q: tracker_timezone %q conflicts with %q", name, cfg.TrackerTimezone, merged.TrackerTimezone)
		}
		if cfg.TrackerTimezone != "" {
			merged.TrackerTimezone = cfg.TrackerTimezone
		}
		if cfg.MermaidMaxSourceCharacters > 0 && merged.MermaidMaxSourceCharacters > 0 && cfg.MermaidMaxSourceCharacters != merged.MermaidMaxSourceCharacters {
			return nil, fmt.Errorf("config %q: mermaid_max_source_characters %d conflicts with %d", name, cfg.MermaidMaxSourceCharacters, merged.MermaidMaxSourceCharacters)
		}
		if cfg.MermaidMaxSourceCharacters > 0 {
			merged.MermaidMaxSourceCharacters = cfg.MermaidMaxSourceCharacters
		}
		if merged.Actions == nil {
			merged.Actions = make(map[string]PromptConfig)
		}
		for action, pc := range cfg.Actions {
			if _, ok := merged.Actions[action]; ok {
				return nil, fmt.Errorf("config %q: action %q is already defined", name, action)
			}
			merged.Actions[action] = pc
		}
		// Lenses concatenate in sorted file order, so the chain's
		// order stays a config fact; a lens identity defined twice is
		// the same conflict the scalar keys refuse
		// (§forgejo/config/review-lenses). The non-empty requirement
		// belongs to Validate, not the merge: one file of a directory
		// may lawfully hold no lenses.
		for _, lens := range cfg.Reviews {
			for _, have := range merged.Reviews {
				if lens.Identity != "" && lens.Identity == have.Identity {
					return nil, fmt.Errorf("config %q: review lens identity %q is already defined", name, lens.Identity)
				}
			}
			merged.Reviews = append(merged.Reviews, lens)
		}
	}
	return merged, nil
}
