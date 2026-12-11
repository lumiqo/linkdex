// Package rust links crates through per-consumer .cargo/config.toml [patch].
package rust

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Masterminds/semver/v3"
	"github.com/lumiqo/linkdex/internal/core"
)

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (*Adapter) Lang() string { return "rust" }

func (*Adapter) Compatible(constraint, version string) bool {
	c := strings.TrimSpace(constraint)
	if c == "" || c == "*" {
		return true
	}
	parts := strings.Split(c, ",")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && p[0] >= '0' && p[0] <= '9' {
			p = "^" + p // cargo's default is caret
		}
		parts[i] = p
	}
	cs, err := semver.NewConstraint(strings.Join(parts, ","))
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
	if !files["Cargo.toml"] {
		return nil, nil
	}
	var m map[string]any
	if _, err := toml.DecodeFile(filepath.Join(dir, "Cargo.toml"), &m); err != nil {
		return nil, err
	}
	pk, ok := m["package"].(map[string]any)
	if !ok {
		return nil, nil // virtual workspace manifest
	}
	name, _ := pk["name"].(string)
	if name == "" {
		return nil, nil
	}
	version, _ := pk["version"].(string)
	pkg := &core.Package{Lang: "rust", Name: name, Version: version, Dir: dir, Manifest: "Cargo.toml"}
	collect := func(tbl any, kind string) {
		t, _ := tbl.(map[string]any)
		for key, v := range t {
			d := core.Dep{Name: key, Kind: kind}
			switch x := v.(type) {
			case string:
				d.Constraint = x
			case map[string]any:
				if _, local := x["path"]; local {
					continue // already a path dependency
				}
				if _, alt := x["registry"]; alt {
					continue // alternate registries are not supported
				}
				if s, ok := x["package"].(string); ok {
					d.Name = s
				}
				if s, ok := x["version"].(string); ok {
					d.Constraint = s
				}
				if s, ok := x["git"].(string); ok {
					d.Source = s
				}
			}
			pkg.Deps = append(pkg.Deps, d)
		}
	}
	collect(m["dependencies"], "runtime")
	collect(m["dev-dependencies"], "dev")
	collect(m["build-dependencies"], "build")
	if t, ok := m["target"].(map[string]any); ok {
		for _, v := range t {
			if tv, ok := v.(map[string]any); ok {
				collect(tv["dependencies"], "runtime")
				collect(tv["dev-dependencies"], "dev")
				collect(tv["build-dependencies"], "build")
			}
		}
	}
	return []*core.Package{pkg}, nil
}

func (*Adapter) Plan(root string, links []core.Link) ([]core.Action, []core.Skip) {
	by := map[string]map[string]string{} // consumer -> entry -> dir
	for _, l := range links {
		if by[l.Consumer.Dir] == nil {
			by[l.Consumer.Dir] = map[string]string{}
		}
		src := "crates-io"
		if l.Dep.Source != "" {
			src = l.Dep.Source
		}
		by[l.Consumer.Dir][src+"\t"+l.Provider.Name] = l.Provider.Dir
	}
	var consumers []string
	for c := range by {
		consumers = append(consumers, c)
	}
	sort.Strings(consumers)
	var acts []core.Action
	for _, c := range consumers {
		var lines, names []string
		for k, dir := range by[c] {
			lines = append(lines, k+"\t"+dir)
			names = append(names, strings.SplitN(k, "\t", 2)[1])
		}
		sort.Strings(lines)
		sort.Strings(names)
		acts = append(acts, core.Action{
			Key:  "rust:" + c,
			Lang: "rust",
			Desc: fmt.Sprintf("%s/.cargo/config.toml patch %s", core.Rel(root, c), strings.Join(names, ", ")),
			Data: map[string]string{"consumer": c, "entries": strings.Join(lines, "\n")},
		})
	}
	return acts, nil
}

func block(entries string) string {
	groups := map[string][]string{}
	var order []string
	for _, l := range strings.Split(entries, "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			continue
		}
		if _, ok := groups[f[0]]; !ok {
			order = append(order, f[0])
		}
		groups[f[0]] = append(groups[f[0]], fmt.Sprintf("%s = { path = %q }\n", f[1], f[2]))
	}
	var sb strings.Builder
	for _, src := range order {
		if src == "crates-io" {
			sb.WriteString("[patch.crates-io]\n")
		} else {
			fmt.Fprintf(&sb, "[patch.%q]\n", src)
		}
		for _, l := range groups[src] {
			sb.WriteString(l)
		}
	}
	return sb.String()
}

func cfgPath(consumer string) string {
	return filepath.Join(consumer, ".cargo", "config.toml")
}

func (*Adapter) Apply(root string, a core.Action, prev *core.Record) (*core.Record, bool, error) {
	path := cfgPath(a.Data["consumer"])
	b, err := os.ReadFile(path)
	created := prev != nil && prev.Data["created"] == "true"
	if os.IsNotExist(err) {
		created = true
	} else if err != nil {
		return nil, false, err
	}
	rest := core.RemoveBlock(string(b))
	var m map[string]any
	if _, err := toml.Decode(rest, &m); err != nil {
		return nil, false, fmt.Errorf("existing %s is not valid TOML: %v", path, err)
	}
	if p, ok := m["patch"].(map[string]any); ok {
		for src := range p {
			if strings.Contains(block(a.Data["entries"]), fmt.Sprintf("[patch.%s]", srcHeader(src))) {
				return nil, false, fmt.Errorf("existing [patch.%s] table in %s; merge manually", src, path)
			}
		}
	}
	rec := &core.Record{Key: a.Key, Lang: "rust", Desc: a.Desc, Data: map[string]string{"consumer": a.Data["consumer"], "entries": a.Data["entries"]}}
	if created {
		rec.Data["created"] = "true"
	}
	out := core.ReplaceBlock(rest, block(a.Data["entries"]))
	if out == string(b) {
		return rec, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	return rec, true, os.WriteFile(path, []byte(out), 0o644)
}

func srcHeader(src string) string {
	if src == "crates-io" {
		return src
	}
	return fmt.Sprintf("%q", src)
}

func (*Adapter) Status(root string, rec core.Record) (bool, string) {
	b, err := os.ReadFile(cfgPath(rec.Data["consumer"]))
	if err != nil {
		return false, "config.toml missing"
	}
	if !strings.Contains(string(b), core.BlockBegin+"\n"+block(rec.Data["entries"])+core.BlockEnd) {
		return false, "patch block missing or changed"
	}
	return true, ""
}

func (*Adapter) Restore(root string, rec core.Record) error {
	path := cfgPath(rec.Data["consumer"])
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	out := core.RemoveBlock(string(b))
	if strings.TrimSpace(out) == "" && rec.Data["created"] == "true" {
		if err := os.Remove(path); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(path)) // only if empty
		return nil
	}
	return os.WriteFile(path, []byte(out), 0o644)
}
