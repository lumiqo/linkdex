// Package node links npm/pnpm/Yarn packages by symlinking into node_modules.
package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/lumiqo/linkdex/internal/core"
)

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (*Adapter) Lang() string { return "node" }

func (*Adapter) Compatible(constraint, version string) bool {
	c := strings.TrimSpace(constraint)
	for _, p := range []string{"workspace:", "file:", "link:", "portal:", "http", "git", "github:", "npm:"} {
		if strings.HasPrefix(c, p) {
			return true
		}
	}
	if c == "" || c == "latest" || c == "*" {
		return true
	}
	cs, err := semver.NewConstraint(c)
	if err != nil {
		return true
	}
	v, err := semver.NewVersion(version)
	if err != nil {
		return true
	}
	nv, _ := v.SetPrerelease("")
	return cs.Check(&nv)
}

func (*Adapter) Detect(dir string, files map[string]bool) ([]*core.Package, error) {
	if !files["package.json"] {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil, err
	}
	var m struct {
		Name       string            `json:"name"`
		Version    string            `json:"version"`
		Deps       map[string]string `json:"dependencies"`
		Dev        map[string]string `json:"devDependencies"`
		Peer       map[string]string `json:"peerDependencies"`
		Optional   map[string]string `json:"optionalDependencies"`
		PackageMgr string            `json:"packageManager"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Name == "" {
		return nil, nil // unnamed packages have no identity
	}
	pkg := &core.Package{Lang: "node", Name: m.Name, Version: m.Version, Dir: dir, Manifest: "package.json",
		Extra: map[string]string{"packageManager": m.PackageMgr}}
	add := func(t map[string]string, kind string) {
		for n, c := range t {
			if strings.HasPrefix(c, "npm:") {
				continue // alias to another package
			}
			pkg.Deps = append(pkg.Deps, core.Dep{Name: n, Constraint: c, Kind: kind})
		}
	}
	add(m.Deps, "runtime")
	add(m.Dev, "dev")
	add(m.Peer, "peer")
	add(m.Optional, "optional")
	return []*core.Package{pkg}, nil
}

// packageManager detects which tool manages a consumer's node_modules.
func packageManager(dir string, hint string) string {
	has := func(n string) bool { return core.Exists(filepath.Join(dir, n)) }
	switch {
	case has("pnpm-lock.yaml") || strings.HasPrefix(hint, "pnpm@"):
		return "pnpm"
	case has("yarn.lock") || strings.HasPrefix(hint, "yarn@"):
		if has(".yarnrc.yml") || has(".yarn") {
			return "yarn-modern"
		}
		if strings.HasPrefix(hint, "yarn@") && !strings.HasPrefix(hint, "yarn@1.") {
			return "yarn-modern"
		}
		return "yarn-classic"
	case has("package-lock.json") || has("npm-shrinkwrap.json"):
		return "npm"
	}
	return "npm"
}

func isPnP(dir string) bool {
	if core.Exists(filepath.Join(dir, ".pnp.cjs")) || core.Exists(filepath.Join(dir, ".pnp.js")) {
		return true
	}
	b, err := os.ReadFile(filepath.Join(dir, ".yarnrc.yml"))
	return err == nil && strings.Contains(string(b), "nodeLinker: pnp")
}

func (*Adapter) Plan(root string, links []core.Link) ([]core.Action, []core.Skip) {
	var acts []core.Action
	var skips []core.Skip
	seen := map[string]bool{}
	for _, l := range links {
		c := l.Consumer
		skip := func(why string) {
			skips = append(skips, core.Skip{Lang: "node", Consumer: core.Rel(root, c.Dir), Provider: l.Provider.Name, Reason: why})
		}
		key := "node:" + c.Dir + ":" + l.Provider.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		pm := packageManager(c.Dir, c.Extra["packageManager"])
		if isPnP(c.Dir) {
			skip("Yarn Plug'n'Play is not supported (use nodeLinker: node-modules)")
			continue
		}
		if st, err := os.Stat(filepath.Join(c.Dir, "node_modules")); err != nil || !st.IsDir() {
			skip("no node_modules; run your package manager's install first")
			continue
		}
		acts = append(acts, core.Action{
			Key: key, Lang: "node",
			Desc: fmt.Sprintf("%s: node_modules/%s -> %s (%s)", core.Rel(root, c.Dir), l.Provider.Name, core.Rel(root, l.Provider.Dir), pm),
			Data: map[string]string{"consumer": c.Dir, "provider": l.Provider.Dir, "name": l.Provider.Name},
		})
	}
	return acts, skips
}

func target(consumer, name string) string {
	return filepath.Join(consumer, "node_modules", filepath.FromSlash(name))
}

func pointsTo(path, provider string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	a, err1 := filepath.EvalSymlinks(path)
	b, err2 := filepath.EvalSymlinks(provider)
	return err1 == nil && err2 == nil && a == b
}

func (*Adapter) Apply(root string, a core.Action, prev *core.Record) (*core.Record, bool, error) {
	d := a.Data
	t := target(d["consumer"], d["name"])
	rec := &core.Record{Key: a.Key, Lang: "node", Desc: a.Desc, Data: map[string]string{
		"consumer": d["consumer"], "provider": d["provider"], "name": d["name"]}}
	backup := ""
	if prev != nil {
		backup = prev.Data["backup"]
	}
	if pointsTo(t, d["provider"]) {
		rec.Data["backup"] = backup
		return rec, false, nil
	}
	bdir := core.BackupPath(root, a.Key)
	if core.Exists(t) {
		// the existing install (possibly refreshed by a reinstall) becomes the backup
		if err := os.RemoveAll(bdir); err != nil {
			return nil, false, err
		}
		if err := os.MkdirAll(bdir, 0o755); err != nil {
			return nil, false, err
		}
		backup = filepath.Join(bdir, "original")
		if err := os.Rename(t, backup); err != nil {
			return nil, false, err
		}
	} else if backup != "" && !core.Exists(backup) {
		backup = ""
	}
	rec.Data["backup"] = backup
	if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
		return rec, false, err
	}
	if err := os.Symlink(d["provider"], t); err != nil {
		return rec, false, err
	}
	return rec, true, nil
}

func (*Adapter) Status(root string, rec core.Record) (bool, string) {
	t := target(rec.Data["consumer"], rec.Data["name"])
	if pointsTo(t, rec.Data["provider"]) {
		return true, ""
	}
	if !core.Exists(t) {
		return false, "link missing (reinstall removed it? run apply)"
	}
	return false, "node_modules entry no longer links to provider (run apply)"
}

func (*Adapter) Restore(root string, rec core.Record) error {
	d := rec.Data
	t := target(d["consumer"], d["name"])
	if pointsTo(t, d["provider"]) {
		if err := os.Remove(t); err != nil {
			return err
		}
		if strings.HasPrefix(d["name"], "@") { // drop empty scope dir we may have created
			_ = os.Remove(filepath.Dir(t))
		}
	} else if core.Exists(t) {
		// someone replaced our link (e.g. reinstall); keep theirs
		_ = os.RemoveAll(filepath.Dir(d["backup"]))
		return nil
	}
	if b := d["backup"]; b != "" && core.Exists(b) {
		if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
			return err
		}
		if err := os.Rename(b, t); err != nil {
			return err
		}
		_ = os.RemoveAll(filepath.Dir(b))
	}
	return nil
}
