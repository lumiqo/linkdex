// Package golang links Go modules through a workspace-level go.work.
package golang

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lumiqo/linkdex/internal/core"
)

const marker = "// linkdex"

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (*Adapter) Lang() string { return "go" }

func (*Adapter) Compatible(constraint, version string) bool { return true }

func stripComment(s string) string {
	if i := strings.Index(s, "//"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

var goVer = regexp.MustCompile(`^\d+(\.\d+){0,2}`)

func (*Adapter) Detect(dir string, files map[string]bool) ([]*core.Package, error) {
	if !files["go.mod"] {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil, err
	}
	pkg := &core.Package{Lang: "go", Dir: dir, Manifest: "go.mod", Extra: map[string]string{}}
	inRequire := false
	for _, raw := range strings.Split(string(b), "\n") {
		indirect := strings.Contains(raw, "// indirect")
		line := stripComment(raw)
		switch {
		case line == "":
		case inRequire:
			if line == ")" {
				inRequire = false
				continue
			}
			addReq(pkg, line, indirect)
		case strings.HasPrefix(line, "module "):
			pkg.Name = strings.Trim(strings.TrimSpace(line[7:]), `"`)
		case strings.HasPrefix(line, "go "):
			pkg.Extra["go"] = strings.TrimSpace(line[3:])
		case line == "require (":
			inRequire = true
		case strings.HasPrefix(line, "require "):
			addReq(pkg, strings.TrimSpace(line[8:]), indirect)
		}
	}
	if pkg.Name == "" {
		return nil, fmt.Errorf("go.mod without module directive")
	}
	return []*core.Package{pkg}, nil
}

func addReq(pkg *core.Package, line string, indirect bool) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return
	}
	kind := "runtime"
	if indirect {
		kind = "indirect"
	}
	pkg.Deps = append(pkg.Deps, core.Dep{Name: f[0], Constraint: f[1], Kind: kind})
}

func (*Adapter) Plan(root string, links []core.Link) ([]core.Action, []core.Skip) {
	if len(links) == 0 {
		return nil, nil
	}
	set := map[string]*core.Package{}
	for _, l := range links {
		set[l.Consumer.Dir] = l.Consumer
		set[l.Provider.Dir] = l.Provider
	}
	var dirs []string
	maxGo := ""
	for d, p := range set {
		dirs = append(dirs, d)
		if cmpGo(p.Extra["go"], maxGo) > 0 {
			maxGo = p.Extra["go"]
		}
	}
	sort.Strings(dirs)
	var rels []string
	for _, d := range dirs {
		rels = append(rels, core.Rel(root, d))
	}
	return []core.Action{{
		Key:  "go:go.work",
		Lang: "go",
		Desc: fmt.Sprintf("go.work use %s", strings.Join(rels, ", ")),
		Data: map[string]string{"dirs": strings.Join(dirs, "\n"), "go": maxGo},
	}}, nil
}

func cmpGo(a, b string) int {
	pa, pb := nums(a), nums(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] > pb[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}

func nums(s string) [3]int {
	var out [3]int
	for i, p := range strings.Split(goVer.FindString(s), ".") {
		if i < 3 {
			out[i], _ = strconv.Atoi(p)
		}
	}
	return out
}

func relUse(root, dir string) string {
	r := core.Rel(root, dir)
	if r == "." {
		return "."
	}
	return "./" + r
}

// used returns the set of paths in `use` directives of a go.work file.
func used(content string) map[string]bool {
	set := map[string]bool{}
	inUse := false
	for _, raw := range strings.Split(content, "\n") {
		line := stripComment(raw)
		switch {
		case inUse:
			if line == ")" {
				inUse = false
			} else if line != "" {
				set[clean(line)] = true
			}
		case line == "use (":
			inUse = true
		case strings.HasPrefix(line, "use "):
			set[clean(line[4:])] = true
		}
	}
	return set
}

func clean(s string) string {
	s = strings.Trim(strings.TrimSpace(s), `"`+"`")
	if s != "." && !strings.HasPrefix(s, "./") && !strings.HasPrefix(s, "../") && !filepath.IsAbs(s) {
		s = "./" + s
	}
	return filepath.ToSlash(filepath.Clean(s))
}

func (*Adapter) Apply(root string, a core.Action, prev *core.Record) (*core.Record, bool, error) {
	path := filepath.Join(root, "go.work")
	b, err := os.ReadFile(path)
	created := false
	content := string(b)
	if prev != nil && prev.Data["created"] == "true" {
		created = true
	}
	if os.IsNotExist(err) {
		created = true
		content = ""
		if v := a.Data["go"]; v != "" {
			content = "go " + v + "\n"
		}
	} else if err != nil {
		return nil, false, err
	}
	have := used(content)
	var added []string
	if prev != nil && prev.Data["added"] != "" {
		added = strings.Split(prev.Data["added"], "\n")
	}
	changed := os.IsNotExist(err)
	for _, d := range strings.Split(a.Data["dirs"], "\n") {
		u := relUse(root, d)
		if have[clean(u)] {
			continue
		}
		if !strings.HasSuffix(content, "\n") && content != "" {
			content += "\n"
		}
		content += "use " + u + " " + marker + "\n"
		added = append(added, u)
		changed = true
	}
	if changed {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return nil, false, err
		}
	}
	data := map[string]string{"added": strings.Join(added, "\n")}
	if created {
		data["created"] = "true"
	}
	return &core.Record{Key: a.Key, Lang: "go", Desc: a.Desc, Data: data}, changed, nil
}

func (*Adapter) Status(root string, rec core.Record) (bool, string) {
	b, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		return false, "go.work missing"
	}
	have := used(string(b))
	for _, u := range strings.Fields(rec.Data["added"]) {
		if !have[clean(u)] {
			return false, "go.work lacks use " + u
		}
	}
	return true, ""
}

func (*Adapter) Restore(root string, rec core.Record) error {
	path := filepath.Join(root, "go.work")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), marker) {
			continue
		}
		keep = append(keep, l)
	}
	out := strings.Join(keep, "\n")
	if rec.Data["created"] == "true" && len(used(out)) == 0 {
		return os.Remove(path)
	}
	return os.WriteFile(path, []byte(out), 0o644)
}
