// Package python links packages into a Python interpreter, either by an
// editable install (default) or by a managed .pth file (source-path mode).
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
	"sort"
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

// ---- interpreter / mode handling ----

const (
	// EnvPython selects an explicit Python executable (path or name on PATH).
	EnvPython = "LINKDEX_PYTHON"
	// EnvMode selects the link method: "editable" (default) or "path".
	EnvMode = "LINKDEX_PYTHON_MODE"

	modeEditable = "editable"
	modePath     = "path"

	pthHeader = "# linkdex managed - do not edit"
)

func venvPython(consumer string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(consumer, ".venv", "Scripts", "python.exe")
	}
	return filepath.Join(consumer, ".venv", "bin", "python")
}

// explicitPython resolves LINKDEX_PYTHON to an absolute path ("" if unset).
func explicitPython() (string, error) {
	p := strings.TrimSpace(os.Getenv(EnvPython))
	if p == "" {
		return "", nil
	}
	if strings.ContainsAny(p, `/\`) {
		return filepath.Abs(p)
	}
	return exec.LookPath(p)
}

func modeFromEnv() (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(os.Getenv(EnvMode))); m {
	case "", modeEditable:
		return modeEditable, nil
	case modePath, "pth":
		return modePath, nil
	default:
		return "", fmt.Errorf("invalid %s %q (want editable or path)", EnvMode, m)
	}
}

// pyOf returns the interpreter recorded in data (older records: the consumer's .venv).
func pyOf(d map[string]string) string {
	if d["python"] != "" {
		return d["python"]
	}
	return venvPython(d["consumer"])
}

func modeOf(d map[string]string) string {
	if d["mode"] == "" {
		return modeEditable
	}
	return d["mode"]
}

func (*Adapter) Plan(root string, links []core.Link) ([]core.Action, []core.Skip) {
	var acts []core.Action
	var skips []core.Skip
	seen := map[string]bool{}
	mode, merr := modeFromEnv()
	ext, perr := explicitPython()
	for _, l := range links {
		c := l.Consumer
		key := "python:" + c.Dir + ":" + l.Provider.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		skip := func(r string) {
			skips = append(skips, core.Skip{Lang: "python", Consumer: core.Rel(root, c.Dir), Provider: l.Provider.Name, Reason: r})
		}
		if merr != nil {
			skip(merr.Error())
			continue
		}
		py := ext
		if perr != nil {
			skip(fmt.Sprintf("%s: %v", EnvPython, perr))
			continue
		}
		if py == "" {
			py = venvPython(c.Dir)
			if !core.Exists(py) {
				skip("no repository-local .venv (create one, e.g. `uv venv`, or pass --python)")
				continue
			}
		} else if !core.Exists(py) {
			skip("python executable not found: " + py)
			continue
		}
		desc := fmt.Sprintf("%s: pip install -e %s into .venv", core.Rel(root, c.Dir), core.Rel(root, l.Provider.Dir))
		if ext != "" && mode == modeEditable {
			desc = fmt.Sprintf("%s: pip install -e %s into %s", core.Rel(root, c.Dir), core.Rel(root, l.Provider.Dir), py)
		}
		if mode == modePath {
			desc = fmt.Sprintf("%s: .pth source path for %s into %s", core.Rel(root, c.Dir), core.Rel(root, l.Provider.Dir), py)
		}
		acts = append(acts, core.Action{Key: key, Lang: "python", Desc: desc,
			Data: map[string]string{"consumer": c.Dir, "provider": l.Provider.Dir, "name": l.Provider.Name,
				"python": py, "mode": mode}})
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

func query(py, name string) (*installInfo, error) {
	cmd := exec.Command(py, "-c", queryScript, name)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("querying %s: %v: %s", py, err, errb.String())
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

func run(consumer, py string, verb string, args ...string) error {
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

// ---- source-path (.pth) mode ----

// sourceRoot returns the directory to put on sys.path (src layout if
// <provider>/src exists, else flat layout) and the top-level import names it provides.
func sourceRoot(provider, name string) (string, []string, error) {
	root, flat := filepath.Join(provider, "src"), false
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		root, flat = provider, true
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return "", nil, err
	}
	var tops []string
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		if e.IsDir() {
			if !identRe.MatchString(n) {
				continue
			}
			if core.Exists(filepath.Join(root, n, "__init__.py")) {
				tops = append(tops, n)
			} else if !flat && hasPy(filepath.Join(root, n)) { // namespace package
				tops = append(tops, n)
			}
		} else if stem, ok := strings.CutSuffix(n, ".py"); ok && identRe.MatchString(stem) {
			if !flat || Normalize(stem) == name {
				tops = append(tops, stem)
			}
		}
	}
	if len(tops) == 0 {
		return "", nil, fmt.Errorf("no importable Python packages found in %s", root)
	}
	sort.Strings(tops)
	return root, tops, nil
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func hasPy(dir string) bool {
	m, _ := filepath.Glob(filepath.Join(dir, "*.py"))
	return len(m) > 0
}

const probeScript = `
import importlib.metadata as m, importlib.util, json, sys, sysconfig
src, name, tops = sys.argv[1], sys.argv[2], sys.argv[3:]
r = {"purelib": sysconfig.get_paths()["purelib"], "dist": None, "mods": {}}
try:
    r["dist"] = m.distribution(name).version
except m.PackageNotFoundError:
    pass
for t in tops:
    try:
        s = importlib.util.find_spec(t)
    except Exception as e:
        s = None
    if s is None:
        r["mods"][t] = None
    else:
        r["mods"][t] = (list(s.submodule_search_locations or []) or [s.origin or ""])
print(json.dumps(r))
`

type probe struct {
	Purelib string              `json:"purelib"`
	Dist    *string             `json:"dist"`
	Mods    map[string][]string `json:"mods"`
}

func runProbe(py, src, name string, tops []string) (*probe, error) {
	args := append([]string{"-I", "-c", probeScript, src, name}, tops...)
	cmd := exec.Command(py, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("probing %s: %v: %s", py, err, strings.TrimSpace(errb.String()))
	}
	var p probe
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func within(path, dir string) bool {
	a, e1 := filepath.EvalSymlinks(path)
	b, e2 := filepath.EvalSymlinks(dir)
	if e1 != nil || e2 != nil {
		return false
	}
	r, err := filepath.Rel(b, a)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// shadowed lists top-level names that do not resolve into src.
func (p *probe) shadowed(src string) []string {
	var bad []string
	for t, locs := range p.Mods {
		if len(locs) == 0 {
			bad = append(bad, t+" (not importable)")
			continue
		}
		for _, l := range locs {
			if !within(l, src) {
				bad = append(bad, fmt.Sprintf("%s (resolves to %s)", t, l))
				break
			}
		}
	}
	sort.Strings(bad)
	return bad
}

func pthPath(purelib, name string) string {
	return filepath.Join(purelib, "linkdex-"+name+".pth")
}

func pthContent(src string) string { return pthHeader + "\n" + src + "\n" }

func ownedPth(path string) (owned, exists bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return strings.HasPrefix(string(b), pthHeader+"\n"), true
}

func applyPath(a core.Action, prev *core.Record, rec *core.Record) (*core.Record, bool, error) {
	d := a.Data
	py := d["python"]
	src, tops, err := sourceRoot(d["provider"], d["name"])
	if err != nil {
		return nil, false, err
	}
	pr, err := runProbe(py, src, d["name"], tops)
	if err != nil {
		return nil, false, err
	}
	path := pthPath(pr.Purelib, d["name"])
	owned, exists := ownedPth(path)
	if exists && !owned {
		return nil, false, fmt.Errorf("%s exists and is not managed by linkdex; refusing to overwrite", path)
	}
	if pr.Dist != nil {
		return nil, false, fmt.Errorf("conflict: %s %s is already installed in %s and takes precedence over a .pth path; uninstall it (or use editable mode)", d["name"], *pr.Dist, pr.Purelib)
	}
	if bad := pr.shadowed(src); exists {
		if len(bad) > 0 {
			return nil, false, fmt.Errorf("conflict: .pth is in place but modules are shadowed: %s", strings.Join(bad, ", "))
		}
	} else {
		var conflicts []string
		for _, b := range bad {
			if !strings.HasSuffix(b, "(not importable)") {
				conflicts = append(conflicts, b)
			}
		}
		if len(conflicts) > 0 {
			return nil, false, fmt.Errorf("conflict: already importable from elsewhere, a .pth path would be searched later: %s", strings.Join(conflicts, ", "))
		}
	}
	rec.Data["pth"] = path
	rec.Data["src"] = src
	rec.Data["tops"] = strings.Join(tops, ",")
	if b, err := os.ReadFile(path); err == nil && string(b) == pthContent(src) {
		if len(pr.shadowed(src)) > 0 {
			return nil, false, fmt.Errorf("conflict: modules are shadowed: %s", strings.Join(pr.shadowed(src), ", "))
		}
		return rec, false, nil
	}
	if err := os.WriteFile(path, []byte(pthContent(src)), 0o644); err != nil {
		return nil, false, fmt.Errorf("writing %s: %v", path, err)
	}
	// verify: the modules must now resolve into the provider
	pr, err = runProbe(py, src, d["name"], tops)
	if err != nil {
		return rec, false, err
	}
	if bad := pr.shadowed(src); len(bad) > 0 {
		return rec, true, fmt.Errorf("linked via %s but not effective: %s", path, strings.Join(bad, ", "))
	}
	return rec, true, nil
}

func (*Adapter) Apply(root string, a core.Action, prev *core.Record) (*core.Record, bool, error) {
	d := a.Data
	if prev != nil && (modeOf(prev.Data) != d["mode"] || pyOf(prev.Data) != d["python"]) {
		return nil, false, fmt.Errorf("already linked with a different mode/interpreter (%s, %s); run `linkdex restore` first", modeOf(prev.Data), pyOf(prev.Data))
	}
	rec := &core.Record{Key: a.Key, Lang: "python", Desc: a.Desc, Data: map[string]string{
		"consumer": d["consumer"], "provider": d["provider"], "name": d["name"], "python": d["python"], "mode": d["mode"]}}
	if d["mode"] == modePath {
		return applyPath(a, prev, rec)
	}
	py := d["python"]
	info, err := query(py, d["name"])
	if err != nil {
		return nil, false, err
	}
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
	if err := run(d["consumer"], py, "install", args...); err != nil {
		return nil, false, err
	}
	return rec, true, nil
}

func (*Adapter) Status(root string, rec core.Record) (bool, string) {
	d := rec.Data
	py := pyOf(d)
	if modeOf(d) == modePath {
		owned, exists := ownedPth(d["pth"])
		if !exists || !owned {
			return false, ".pth file missing (run apply)"
		}
		tops := strings.Split(d["tops"], ",")
		pr, err := runProbe(py, d["src"], d["name"], tops)
		if err != nil {
			return false, err.Error()
		}
		if pr.Dist != nil {
			return false, fmt.Sprintf("conflict: installed %s %s shadows the source path", d["name"], *pr.Dist)
		}
		if bad := pr.shadowed(d["src"]); len(bad) > 0 {
			return false, "not effective, shadowed: " + strings.Join(bad, ", ")
		}
		return true, ""
	}
	info, err := query(py, d["name"])
	if err != nil {
		return false, err.Error()
	}
	if !info.editableAt(d["provider"]) {
		return false, "not installed editable from provider (run apply)"
	}
	return true, ""
}

func (*Adapter) Restore(root string, rec core.Record) error {
	d := rec.Data
	py := pyOf(d)
	if modeOf(d) == modePath {
		if owned, _ := ownedPth(d["pth"]); owned {
			return os.Remove(d["pth"])
		}
		return nil
	}
	if !core.Exists(py) {
		return nil
	}
	info, err := query(py, d["name"])
	if err != nil {
		return err
	}
	if !info.editableAt(d["provider"]) {
		return nil // someone else changed it; leave it alone
	}
	if err := run(d["consumer"], py, "uninstall", d["name"]); err != nil {
		return err
	}
	if v := d["prev_version"]; v != "" {
		args := append(strings.Fields(os.Getenv("LINKDEX_PIP_ARGS")), d["name"]+"=="+v)
		return run(d["consumer"], py, "install", args...)
	}
	return nil
}
