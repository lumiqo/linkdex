// Package core contains the language-independent engine of linkdex:
// discovery, matching, planning, and state handling.
package core

// Dep is a declared dependency of a package.
type Dep struct {
	Name       string // identity of the dependency (normalized per language)
	Constraint string // version constraint as written, may be empty
	Kind       string // runtime, dev, peer, build, optional ...
	Source     string // adapter specific (e.g. rust: "" = crates.io, or git URL)
}

// Package is a locally discovered package identified by its manifest.
type Package struct {
	Lang     string
	Name     string
	Version  string
	Dir      string // absolute directory containing the manifest
	Manifest string // manifest file name
	Deps     []Dep
	Extra    map[string]string // adapter specific metadata
}

// Link says that Consumer declares a dependency satisfied by local Provider.
type Link struct {
	Consumer *Package
	Provider *Package
	Dep      Dep
}

// Action is a planned change produced by an adapter.
type Action struct {
	Key  string // stable identity, used to find the matching state record
	Lang string
	Desc string
	Data map[string]string
}

// Skip documents a link that cannot be applied.
type Skip struct {
	Lang     string
	Consumer string
	Provider string
	Reason   string
}

// Record is persisted state for an applied action.
type Record struct {
	Key  string            `json:"key"`
	Lang string            `json:"lang"`
	Desc string            `json:"desc"`
	Data map[string]string `json:"data,omitempty"`
}

// Adapter implements one language ecosystem.
type Adapter interface {
	Lang() string
	// Detect inspects one directory (files = file names in it) and returns
	// packages whose manifest lives there.
	Detect(dir string, files map[string]bool) ([]*Package, error)
	// Compatible reports whether version satisfies constraint. Unknown
	// syntax must be treated as compatible.
	Compatible(constraint, version string) bool
	// Plan converts links into actions (and skips for impossible ones).
	Plan(root string, links []Link) ([]Action, []Skip)
	// Apply performs an action idempotently. prev is the existing state
	// record, if any. Returns the record to store and whether anything changed.
	Apply(root string, a Action, prev *Record) (*Record, bool, error)
	// Status verifies a recorded action: ok and a short detail.
	Status(root string, rec Record) (bool, string)
	// Restore reverts a recorded action.
	Restore(root string, rec Record) error
}

// Issue describes an ambiguity or incompatibility for a dependency.
type Issue struct {
	Consumer   *Package
	Dep        Dep
	Candidates []*Package
}
