// Package python links packages with editable installs into a consumer's .venv.
package python

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/lumiqo/linkdex/internal/core"
)

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (*Adapter) Lang() string { return "python" }

var sepRe = regexp.MustCompile(`[-_.]+`)

// Normalize implements PEP 503 name normalization.
func Normalize(n string) string { return sepRe.ReplaceAllString(strings.ToLower(n), "-") }

var reqRe = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)\s*(\[[^\]]*\])?\s*(.*?)\s*(;.*)?$`)

func parseReq(s string, kind string) (core.Dep, bool) {
	m := reqRe.FindStringSubmatch(s)
	if m == nil {
		return core.Dep{}, false
	}
	c := strings.Trim(strings.TrimSpace(m[3]), "()")
	if strings.HasPrefix(c, "@") {
		c = "" // direct URL reference
	}
	return core.Dep{Name: Normalize(m[1]), Constraint: c, Kind: kind}, true
}

func (*Adapter) Detect(dir string, files map[string]bool) ([]*core.Package, error) {
	if !files["pyproject.toml"] {
		return nil, nil
	}
	var m struct {
		Project struct {
			Name     string              `toml:"name"`
			Version  string              `toml:"version"`
			Deps     []string            `toml:"dependencies"`
			Optional map[string][]string `toml:"optional-dependencies"`
		} `toml:"project"`
		Groups map[string][]any `toml:"dependency-groups"`
	}
	if _, err := toml.DecodeFile(filepath.Join(dir, "pyproject.toml"), &m); err != nil {
		return nil, err
	}
	if m.Project.Name == "" {
		return nil, nil
	}
	pkg := &core.Package{Lang: "python", Name: Normalize(m.Project.Name), Version: m.Project.Version, Dir: dir, Manifest: "pyproject.toml"}
	for _, r := range m.Project.Deps {
		if d, ok := parseReq(r, "runtime"); ok {
			pkg.Deps = append(pkg.Deps, d)
		}
	}
	for _, rs := range m.Project.Optional {
		for _, r := range rs {
			if d, ok := parseReq(r, "optional"); ok {
				pkg.Deps = append(pkg.Deps, d)
			}
		}
	}
	for _, rs := range m.Groups {
		for _, r := range rs {
			if s, ok := r.(string); ok {
				if d, ok := parseReq(s, "dev"); ok {
					pkg.Deps = append(pkg.Deps, d)
				}
			}
		}
	}
	return []*core.Package{pkg}, nil
}

// ---- version specifiers (small PEP 440 subset) ----

func release(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	var out []int
	for _, p := range strings.Split(v, ".") {
		n := 0
		digits := ""
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				break
			}
			digits += string(ch)
		}
		if digits == "" {
			break
		}
		n, _ = strconv.Atoi(digits)
		out = append(out, n)
		if len(digits) != len(p) {
			break // pre/post/dev suffix ends the release segment
		}
	}
	return out
}

func cmp(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

func (*Adapter) Compatible(constraint, version string) bool {
	v := release(version)
	if len(v) == 0 {
		return true
	}
	for _, spec := range strings.Split(constraint, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		op := ""
		for _, o := range []string{"===", "~=", "==", "!=", ">=", "<=", ">", "<"} {
			if strings.HasPrefix(spec, o) {
				op = o
				break
			}
		}
		if op == "" {
			return true
		}
		arg := strings.TrimSpace(spec[len(op):])
		wild := strings.HasSuffix(arg, ".*")
		w := release(strings.TrimSuffix(arg, ".*"))
		if len(w) == 0 {
			return true
		}
		c := cmp(v, w)
		ok := true
		switch op {
		case ">=":
			ok = c >= 0
		case "<=":
			ok = c <= 0
		case ">":
			ok = c > 0
		case "<":
			ok = c < 0
		case "==", "===":
			if wild {
				ok = len(v) >= len(w) && cmp(v[:len(w)], w) == 0
			} else {
				ok = c == 0
			}
		case "!=":
			if wild {
				ok = !(len(v) >= len(w) && cmp(v[:len(w)], w) == 0)
			} else {
				ok = c != 0
			}
		case "~=":
			if len(w) < 2 {
				return true
			}
			ok = c >= 0 && cmp(v[:min(len(v), len(w)-1)], w[:len(w)-1]) == 0
		}
		if !ok {
			return false
		}
	}
	return true
}

// ---- venv handling ----

func venvPython(consumer string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(consumer, ".venv", "Scripts", "python.exe")
	}
	return filepath.Join(consumer, ".venv", "bin", "python")
}

func (*Adapter) Plan(root string, links []core.Link) ([]core.Action, []core.Skip) {
	var acts []core.Action
	var skips []core.Skip
	seen := map[string]bool{}
	for _, l := range links {
		c := l.Consumer
		key := "python:" + c.Dir + ":" + l.Provider.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		py := venvPython(c.Dir)
		if !core.Exists(py) {
			skips = append(skips, core.Skip{Lang: "python", Consumer: core.Rel(root, c.Dir), Provider: l.Provider.Name,
				Reason: "no repository-local .venv (create one, e.g. `uv venv`)"})
			continue
		}
		acts = append(acts, core.Action{Key: key, Lang: "python",
			Desc: fmt.Sprintf("%s: pip install -e %s into .venv", core.Rel(root, c.Dir), core.Rel(root, l.Provider.Dir)),
			Data: map[string]string{"consumer": c.Dir, "provider": l.Provider.Dir, "name": l.Provider.Name}})
	}
	return acts, skips
}

type installInfo struct {
	Version string `json:"v"`
	URL     *struct {
		URL string `json:"url"`
	} `json:"u"`
}

const queryScript = `
import importlib.metadata as m, json, sys
try:
    d = m.distribution(sys.argv[1])
    u = d.read_text("direct_url.json")
    print(json.dumps({"v": d.version, "u": json.loads(u) if u else None}))
except m.PackageNotFoundError:
    print("null")
`

func query(consumer, name string) (*installInfo, error) {
	cmd := exec.Command(venvPython(consumer), "-c", queryScript, name)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("querying .venv: %v: %s", err, errb.String())
	}
	var info *installInfo
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &info); err != nil {
		return nil, err
	}
	return info, nil
}

func (i *installInfo) editableAt(dir string) bool {
	if i == nil || i.URL == nil {
		return false
	}
	u := strings.TrimPrefix(i.URL.URL, "file://")
	a, e1 := filepath.EvalSymlinks(u)
	b, e2 := filepath.EvalSymlinks(dir)
	return e1 == nil && e2 == nil && a == b
}

func run(consumer string, verb string, args ...string) error {
	py := venvPython(consumer)
	var cmd *exec.Cmd
	if uv, err := exec.LookPath("uv"); err == nil {
		cmd = exec.Command(uv, append([]string{"pip", verb, "--python", py}, args...)...)
	} else {
		a := []string{"-m", "pip", verb}
		if verb == "uninstall" {
			a = append(a, "-y")
		}
		cmd = exec.Command(py, append(a, args...)...)
	}
	cmd.Dir = consumer
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, strings.TrimSpace(out.String()))
	}
	return nil
}

func (*Adapter) Apply(root string, a core.Action, prev *core.Record) (*core.Record, bool, error) {
	d := a.Data
	info, err := query(d["consumer"], d["name"])
	if err != nil {
		return nil, false, err
	}
	rec := &core.Record{Key: a.Key, Lang: "python", Desc: a.Desc, Data: map[string]string{
		"consumer": d["consumer"], "provider": d["provider"], "name": d["name"]}}
	if prev != nil {
		rec.Data["prev_version"] = prev.Data["prev_version"]
	}
	if info.editableAt(d["provider"]) {
		return rec, false, nil
	}
	if info != nil && info.URL == nil { // a regular install: remember for restore
		rec.Data["prev_version"] = info.Version
	}
	// LINKDEX_PIP_ARGS lets users pass extra installer flags (e.g. --no-build-isolation, --no-deps)
	args := append(strings.Fields(os.Getenv("LINKDEX_PIP_ARGS")), "-e", d["provider"])
	if err := run(d["consumer"], "install", args...); err != nil {
		return nil, false, err
	}
	return rec, true, nil
}

func (*Adapter) Status(root string, rec core.Record) (bool, string) {
	info, err := query(rec.Data["consumer"], rec.Data["name"])
	if err != nil {
		return false, err.Error()
	}
	if !info.editableAt(rec.Data["provider"]) {
		return false, "not installed editable from provider (run apply)"
	}
	return true, ""
}

func (*Adapter) Restore(root string, rec core.Record) error {
	d := rec.Data
	if !core.Exists(venvPython(d["consumer"])) {
		return nil
	}
	info, err := query(d["consumer"], d["name"])
	if err != nil {
		return err
	}
	if !info.editableAt(d["provider"]) {
		return nil // someone else changed it; leave it alone
	}
	if err := run(d["consumer"], "uninstall", d["name"]); err != nil {
		return err
	}
	if v := d["prev_version"]; v != "" {
		args := append(strings.Fields(os.Getenv("LINKDEX_PIP_ARGS")), d["name"]+"=="+v)
		return run(d["consumer"], "install", args...)
	}
	return nil
}
