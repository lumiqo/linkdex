package core

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options configure a run.
type Options struct {
	Root   string
	Depth  int
	DryRun bool
	Out    io.Writer
	// Members, when set, replace the search below Root: each member directory
	// is searched (to Depth below itself) for packages. State and go.work
	// stay in Root. Members and Targets are absolute, symlink-free paths.
	Members []string
	// Targets are the directories that may be modified: only packages inside
	// them are linked as consumers and, for install, they are the directories
	// installed into. Everything discovered can still serve as a provider.
	// Empty means every discovered package.
	Targets []string
	// Timeout bounds the install phase (0 = unlimited).
	Timeout time.Duration
	// RequireTracked only trusts Git-tracked installer inputs.
	RequireTracked bool
	// Porcelain prints install results as "install<TAB>path<TAB>result".
	Porcelain bool
}

// Engine ties adapters and options together.
type Engine struct {
	Opts     Options
	Adapters []Adapter
}

// Plan is the result of discovery and matching.
type Plan struct {
	Packages     []*Package
	Links        []Link
	Ambiguous    []Issue
	Incompatible []Issue
	Warnings     []string
	Actions      []Action
	Skips        []Skip
}

var skipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "target": true, "venv": true,
	"__pycache__": true,
}

func (e *Engine) adapter(lang string) Adapter {
	for _, a := range e.Adapters {
		if a.Lang() == lang {
			return a
		}
	}
	return nil
}

// Discover walks the root (or the members) up to Depth and builds the plan.
func (e *Engine) Discover() (*Plan, error) {
	root := e.Opts.Root
	p := &Plan{}
	bases := e.Opts.Members
	if len(bases) == 0 {
		bases = []string{root}
	}
	seen := map[string]bool{}
	for _, base := range bases {
		if err := e.walk(p, base, seen); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(p.Packages, func(i, j int) bool {
		a, b := p.Packages[i], p.Packages[j]
		if a.Lang != b.Lang {
			return a.Lang < b.Lang
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Dir < b.Dir
	})
	e.match(p)
	e.restrict(p)
	byLang := map[string][]Link{}
	for _, l := range p.Links {
		byLang[l.Consumer.Lang] = append(byLang[l.Consumer.Lang], l)
	}
	for _, a := range e.Adapters {
		acts, skips := a.Plan(root, byLang[a.Lang()])
		p.Actions = append(p.Actions, acts...)
		p.Skips = append(p.Skips, skips...)
	}
	return p, nil
}

func (e *Engine) walk(p *Plan, base string, seen map[string]bool) error {
	root := e.Opts.Root
	return filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(base, path)
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, string(filepath.Separator)) + 1
			name := d.Name()
			if strings.HasPrefix(name, ".") || skipDirs[name] {
				return filepath.SkipDir
			}
		}
		if depth > e.Opts.Depth {
			return filepath.SkipDir
		}
		if seen[path] { // reached through another member: already detected
			return nil
		}
		seen[path] = true
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil
		}
		files := map[string]bool{}
		for _, en := range entries {
			if !en.IsDir() {
				files[en.Name()] = true
			}
		}
		for _, a := range e.Adapters {
			pkgs, err := a.Detect(path, files)
			if err != nil {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s: %v", Rel(root, path), err))
				continue
			}
			p.Packages = append(p.Packages, pkgs...)
		}
		return nil
	})
}

// inTargets reports whether dir is inside a modification target.
func (e *Engine) inTargets(dir string) bool {
	if len(e.Opts.Targets) == 0 {
		return true
	}
	for _, t := range e.Opts.Targets {
		if r, err := filepath.Rel(t, dir); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// restrict drops everything whose consumer lies outside the targets.
func (e *Engine) restrict(p *Plan) {
	if len(e.Opts.Targets) == 0 {
		return
	}
	links := p.Links[:0]
	for _, l := range p.Links {
		if e.inTargets(l.Consumer.Dir) {
			links = append(links, l)
		}
	}
	p.Links = links
	keep := func(in []Issue) []Issue {
		var out []Issue
		for _, i := range in {
			if e.inTargets(i.Consumer.Dir) {
				out = append(out, i)
			}
		}
		return out
	}
	p.Ambiguous, p.Incompatible = keep(p.Ambiguous), keep(p.Incompatible)
}

func (e *Engine) match(p *Plan) {
	index := map[string][]*Package{}
	for _, pkg := range p.Packages {
		k := pkg.Lang + "\x00" + pkg.Name
		index[k] = append(index[k], pkg)
	}
	for _, c := range p.Packages {
		ad := e.adapter(c.Lang)
		for _, d := range c.Deps {
			var cands []*Package
			for _, cand := range index[c.Lang+"\x00"+d.Name] {
				if cand.Dir != c.Dir {
					cands = append(cands, cand)
				}
			}
			switch {
			case len(cands) == 0:
			case len(cands) > 1:
				p.Ambiguous = append(p.Ambiguous, Issue{c, d, cands})
			default:
				prov := cands[0]
				if d.Constraint != "" && prov.Version != "" && !ad.Compatible(d.Constraint, prov.Version) {
					p.Incompatible = append(p.Incompatible, Issue{c, d, cands})
					continue
				}
				p.Links = append(p.Links, Link{c, prov, d})
			}
		}
	}
}

func (e *Engine) printf(f string, a ...any) { fmt.Fprintf(e.Opts.Out, f, a...) }

// Report prints the discovery result.
func (e *Engine) Report(p *Plan) {
	root := e.Opts.Root
	e.printf("Root: %s (depth %d)\n\nPackages (%d):\n", root, e.Opts.Depth, len(p.Packages))
	for _, k := range p.Packages {
		v := k.Version
		if v == "" {
			v = "-"
		}
		e.printf("  [%s] %s %s  (%s)\n", k.Lang, k.Name, v, Rel(root, k.Dir))
	}
	e.printf("\nLinks (%d):\n", len(p.Links))
	for _, l := range p.Links {
		c := l.Dep.Constraint
		if c == "" {
			c = "any"
		}
		e.printf("  [%s] %s -> %s %s  (requires %s, %s)\n", l.Consumer.Lang, Rel(root, l.Consumer.Dir), l.Provider.Name, Rel(root, l.Provider.Dir), c, l.Dep.Kind)
	}
	if len(p.Ambiguous) > 0 {
		e.printf("\nAmbiguous identities (not linked):\n")
		for _, i := range p.Ambiguous {
			var ds []string
			for _, c := range i.Candidates {
				ds = append(ds, fmt.Sprintf("%s@%s", Rel(root, c.Dir), c.Version))
			}
			e.printf("  [%s] %s needs %q: candidates %s\n", i.Consumer.Lang, Rel(root, i.Consumer.Dir), i.Dep.Name, strings.Join(ds, ", "))
		}
	}
	if len(p.Incompatible) > 0 {
		e.printf("\nIncompatible versions (not linked):\n")
		for _, i := range p.Incompatible {
			c := i.Candidates[0]
			e.printf("  [%s] %s requires %s %s but %s is %s\n", i.Consumer.Lang, Rel(root, i.Consumer.Dir), i.Dep.Name, i.Dep.Constraint, Rel(root, c.Dir), c.Version)
		}
	}
	if len(p.Skips) > 0 {
		e.printf("\nSkipped:\n")
		for _, s := range p.Skips {
			e.printf("  [%s] %s -> %s: %s\n", s.Lang, s.Consumer, s.Provider, s.Reason)
		}
	}
	if len(p.Warnings) > 0 {
		e.printf("\nWarnings:\n")
		for _, w := range p.Warnings {
			e.printf("  %s\n", w)
		}
	}
	e.printf("\nPlanned actions (%d):\n", len(p.Actions))
	for _, a := range p.Actions {
		e.printf("  [%s] %s\n", a.Lang, a.Desc)
	}
}

// Scan discovers and reports without changing anything.
func (e *Engine) Scan() error {
	p, err := e.Discover()
	if err != nil {
		return err
	}
	e.Report(p)
	return nil
}

// Apply performs (or with DryRun, previews) the planned actions.
func (e *Engine) Apply() error {
	p, err := e.Discover()
	if err != nil {
		return err
	}
	if e.Opts.DryRun {
		e.Report(p)
		e.printf("\nDry run: nothing changed.\n")
		return nil
	}
	st, err := LoadState(e.Opts.Root)
	if err != nil {
		return err
	}
	failures := 0
	for _, a := range p.Actions {
		rec, changed, err := e.adapter(a.Lang).Apply(e.Opts.Root, a, st.Find(a.Key))
		if err != nil {
			failures++
			e.printf("error:     [%s] %s: %v\n", a.Lang, a.Desc, err)
			if rec != nil { // partially applied: remember it so restore can clean up
				st.Put(*rec)
			}
			continue
		}
		st.Put(*rec)
		if changed {
			e.printf("applied:   [%s] %s\n", a.Lang, a.Desc)
		} else {
			e.printf("unchanged: [%s] %s\n", a.Lang, a.Desc)
		}
	}
	for _, s := range p.Skips {
		e.printf("skipped:   [%s] %s -> %s: %s\n", s.Lang, s.Consumer, s.Provider, s.Reason)
	}
	for _, i := range p.Ambiguous {
		e.printf("ambiguous: [%s] %s needs %q (%d candidates)\n", i.Consumer.Lang, Rel(e.Opts.Root, i.Consumer.Dir), i.Dep.Name, len(i.Candidates))
	}
	for _, i := range p.Incompatible {
		e.printf("incompatible: [%s] %s needs %s %s\n", i.Consumer.Lang, Rel(e.Opts.Root, i.Consumer.Dir), i.Dep.Name, i.Dep.Constraint)
	}
	if err := st.Save(e.Opts.Root); err != nil {
		return err
	}
	if failures > 0 {
		return fmt.Errorf("%d action(s) failed", failures)
	}
	return nil
}

// Status compares recorded and planned actions with reality.
func (e *Engine) Status() error {
	p, err := e.Discover()
	if err != nil {
		return err
	}
	st, err := LoadState(e.Opts.Root)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range st.Records {
		seen[r.Key] = true
		ad := e.adapter(r.Lang)
		if ad == nil {
			continue
		}
		ok, detail := ad.Status(e.Opts.Root, r)
		tag := "linked "
		if !ok {
			tag = "drifted"
		}
		e.printf("%s  [%s] %s", tag, r.Lang, r.Desc)
		if detail != "" {
			e.printf(" (%s)", detail)
		}
		e.printf("\n")
	}
	for _, a := range p.Actions {
		if !seen[a.Key] {
			e.printf("pending  [%s] %s\n", a.Lang, a.Desc)
		}
	}
	for _, s := range p.Skips {
		e.printf("skipped  [%s] %s -> %s: %s\n", s.Lang, s.Consumer, s.Provider, s.Reason)
	}
	for _, i := range p.Ambiguous {
		e.printf("ambiguous [%s] %s needs %q\n", i.Consumer.Lang, Rel(e.Opts.Root, i.Consumer.Dir), i.Dep.Name)
	}
	for _, i := range p.Incompatible {
		e.printf("incompatible [%s] %s needs %s %s\n", i.Consumer.Lang, Rel(e.Opts.Root, i.Consumer.Dir), i.Dep.Name, i.Dep.Constraint)
	}
	if len(st.Records) == 0 && len(p.Actions) == 0 {
		e.printf("nothing linked, nothing to link\n")
	}
	return nil
}

// Restore reverts everything recorded in the state, newest first.
func (e *Engine) Restore() error {
	st, err := LoadState(e.Opts.Root)
	if err != nil {
		return err
	}
	failures := 0
	recs := append([]Record(nil), st.Records...)
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if e.Opts.DryRun {
			e.printf("would restore: [%s] %s\n", r.Lang, r.Desc)
			continue
		}
		ad := e.adapter(r.Lang)
		if ad == nil {
			continue
		}
		if err := ad.Restore(e.Opts.Root, r); err != nil {
			failures++
			e.printf("error:    [%s] %s: %v\n", r.Lang, r.Desc, err)
			continue
		}
		st.Remove(r.Key)
		e.printf("restored: [%s] %s\n", r.Lang, r.Desc)
	}
	if e.Opts.DryRun {
		return nil
	}
	if len(recs) == 0 {
		e.printf("nothing to restore\n")
	}
	if err := st.Save(e.Opts.Root); err != nil {
		return err
	}
	if failures > 0 {
		return fmt.Errorf("%d restore(s) failed; state kept for retry", failures)
	}
	return nil
}
