package integration

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lumiqo/linkdex/internal/adapters/golang"
	"github.com/lumiqo/linkdex/internal/adapters/node"
	"github.com/lumiqo/linkdex/internal/adapters/python"
	"github.com/lumiqo/linkdex/internal/adapters/rust"
	"github.com/lumiqo/linkdex/internal/core"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func engine(t *testing.T, root string, dry bool) (*core.Engine, *bytes.Buffer) {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	return &core.Engine{
		Opts:     core.Options{Root: root, Depth: 3, DryRun: dry, Out: buf},
		Adapters: []core.Adapter{golang.New(), rust.New(), python.New(), node.New()},
	}, buf
}

func must(t *testing.T, err error, out *bytes.Buffer) {
	t.Helper()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func resolves(t *testing.T, path, want string) {
	t.Helper()
	got, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	w, _ := filepath.EvalSymlinks(want)
	if got != w {
		t.Fatalf("%s resolves to %s, want %s", path, got, w)
	}
}

// ---------- Node ----------

func nodeFixture(t *testing.T, root string) {
	write(t, root, "repos/acme/lib/package.json", `{"name":"@scope/lib","version":"1.2.0"}`)
	write(t, root, "repos/acme/lib/index.js", `module.exports = "local"`)
	const reg = `{"name":"@scope/lib","version":"1.0.0"}`
	app := func(dir string, extra string) {
		write(t, root, "repos/acme/"+dir+"/package.json", `{"name":"`+dir+`","version":"0.1.0","dependencies":{"@scope/lib":"^1.0.0"}}`)
		write(t, root, "repos/acme/"+dir+"/"+extra, "")
	}
	// npm: plain directory install
	app("app-npm", "package-lock.json")
	write(t, root, "repos/acme/app-npm/node_modules/@scope/lib/package.json", reg)
	// pnpm: symlink into virtual store
	app("app-pnpm", "pnpm-lock.yaml")
	write(t, root, "repos/acme/app-pnpm/node_modules/.pnpm/@scope+lib@1.0.0/node_modules/@scope/lib/package.json", reg)
	if err := os.MkdirAll(filepath.Join(root, "repos/acme/app-pnpm/node_modules/@scope"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../.pnpm/@scope+lib@1.0.0/node_modules/@scope/lib", filepath.Join(root, "repos/acme/app-pnpm/node_modules/@scope/lib")); err != nil {
		t.Fatal(err)
	}
	// yarn classic and modern (node-modules linker)
	app("app-yarn1", "yarn.lock")
	write(t, root, "repos/acme/app-yarn1/node_modules/@scope/lib/package.json", reg)
	app("app-yarn4", "yarn.lock")
	write(t, root, "repos/acme/app-yarn4/.yarnrc.yml", "nodeLinker: node-modules\n")
	write(t, root, "repos/acme/app-yarn4/node_modules/@scope/lib/package.json", reg)
	// yarn pnp: unsupported
	app("app-pnp", "yarn.lock")
	write(t, root, "repos/acme/app-pnp/.pnp.cjs", "")
	write(t, root, "repos/acme/app-pnp/node_modules/.keep", "")
	// not installed yet
	app("app-fresh", "package-lock.json")
}

func TestNodeLayouts(t *testing.T) {
	root := t.TempDir()
	nodeFixture(t, root)
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	lib := filepath.Join(e.Opts.Root, "repos/acme/lib")
	for _, app := range []string{"app-npm", "app-pnpm", "app-yarn1", "app-yarn4"} {
		resolves(t, filepath.Join(e.Opts.Root, "repos/acme", app, "node_modules/@scope/lib"), lib)
		// node's resolution through the link
		if _, err := exec.LookPath("node"); err == nil {
			c := exec.Command("node", "-e", `console.log(require("@scope/lib"))`)
			c.Dir = filepath.Join(e.Opts.Root, "repos/acme", app)
			b, err := c.CombinedOutput()
			if err != nil || strings.TrimSpace(string(b)) != "local" {
				t.Fatalf("%s: node resolved %q err=%v", app, b, err)
			}
		}
	}
	if !strings.Contains(out.String(), "Plug'n'Play") || !strings.Contains(out.String(), "no node_modules") {
		t.Fatalf("expected skips reported:\n%s", out)
	}
	// manifests and lockfiles untouched
	if read(t, e.Opts.Root, "repos/acme/lib/package.json") != `{"name":"@scope/lib","version":"1.2.0"}` {
		t.Fatal("manifest changed")
	}
	// repeatable
	e, out = engine(t, root, false)
	must(t, e.Apply(), out)
	if strings.Contains(out.String(), "applied:") {
		t.Fatalf("second apply should be unchanged:\n%s", out)
	}
	// status, then simulate a reinstall wiping the link
	e, out = engine(t, root, false)
	must(t, e.Status(), out)
	if strings.Contains(out.String(), "drifted") {
		t.Fatalf("unexpected drift:\n%s", out)
	}
	npm := filepath.Join(e.Opts.Root, "repos/acme/app-npm/node_modules/@scope")
	os.RemoveAll(npm)
	write(t, e.Opts.Root, "repos/acme/app-npm/node_modules/@scope/lib/package.json", `{"name":"@scope/lib","version":"1.0.1"}`)
	e, out = engine(t, root, false)
	must(t, e.Status(), out)
	if !strings.Contains(out.String(), "drifted") {
		t.Fatalf("drift not detected:\n%s", out)
	}
	must(t, e.Apply(), out)
	// restore
	e, out = engine(t, root, false)
	must(t, e.Restore(), out)
	if read(t, e.Opts.Root, "repos/acme/app-npm/node_modules/@scope/lib/package.json") != `{"name":"@scope/lib","version":"1.0.1"}` {
		t.Fatal("npm original not restored")
	}
	p := filepath.Join(e.Opts.Root, "repos/acme/app-pnpm/node_modules/@scope/lib")
	if l, err := os.Readlink(p); err != nil || l != "../.pnpm/@scope+lib@1.0.0/node_modules/@scope/lib" {
		t.Fatalf("pnpm symlink not restored: %v %v", l, err)
	}
	if read(t, e.Opts.Root, "repos/acme/app-yarn4/node_modules/@scope/lib/package.json") != `{"name":"@scope/lib","version":"1.0.0"}` {
		t.Fatal("yarn original not restored")
	}
	if core.Exists(filepath.Join(e.Opts.Root, ".linkdex")) {
		t.Fatal("state not cleaned")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	root := t.TempDir()
	nodeFixture(t, root)
	e, out := engine(t, root, true)
	must(t, e.Apply(), out)
	if core.Exists(filepath.Join(root, ".linkdex")) {
		t.Fatal("dry run wrote state")
	}
	if !strings.Contains(out.String(), "Planned actions (4)") {
		t.Fatalf("plan:\n%s", out)
	}
	resolvesNot := read(t, root, "repos/acme/app-npm/node_modules/@scope/lib/package.json")
	if !strings.Contains(resolvesNot, "1.0.0") {
		t.Fatal("changed")
	}
}

func TestAmbiguousAndIncompatible(t *testing.T) {
	root := t.TempDir()
	write(t, root, "workspace/lib-a/package.json", `{"name":"dup","version":"1.0.0"}`)
	write(t, root, "workspace/lib-b/package.json", `{"name":"dup","version":"1.1.0"}`)
	write(t, root, "workspace/old/package.json", `{"name":"old","version":"0.5.0"}`)
	write(t, root, "workspace/app/package.json", `{"name":"app","dependencies":{"dup":"^1.0.0","old":"^2.0.0"}}`)
	write(t, root, "workspace/app/node_modules/.keep", "")
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	s := out.String()
	if !strings.Contains(s, "ambiguous") || !strings.Contains(s, "incompatible") {
		t.Fatalf("expected reports:\n%s", s)
	}
	if core.Exists(filepath.Join(root, "workspace/app/node_modules/dup")) || core.Exists(filepath.Join(root, "workspace/app/node_modules/old")) {
		t.Fatal("must not link")
	}
}

func TestSimultaneousWorkspaces(t *testing.T) {
	base := t.TempDir()
	var roots []string
	for _, w := range []string{"ws1", "ws2"} {
		r := filepath.Join(base, w)
		nodeFixture(t, r)
		roots = append(roots, r)
	}
	for _, r := range roots {
		e, out := engine(t, r, false)
		must(t, e.Apply(), out)
	}
	e, out := engine(t, roots[0], false)
	must(t, e.Restore(), out)
	if core.Exists(filepath.Join(roots[0], ".linkdex")) || !core.Exists(filepath.Join(roots[1], ".linkdex/state.json")) {
		t.Fatal("workspaces not independent")
	}
	l2, _ := filepath.EvalSymlinks(filepath.Join(roots[1], "repos/acme/app-yarn1/node_modules/@scope/lib"))
	r1, _ := filepath.EvalSymlinks(roots[1])
	if l2 != filepath.Join(r1, "repos/acme/lib") {
		t.Fatalf("ws2 link wrong: %s", l2)
	}
}

// ---------- Go ----------

func TestGoWorkspace(t *testing.T) {
	root := t.TempDir()
	write(t, root, "workspace/lib/go.mod", "module example.com/lib\n\ngo 1.22\n")
	write(t, root, "workspace/lib/lib.go", "package lib\n\nfunc Hello() string { return \"hi\" }\n")
	write(t, root, "workspace/app/go.mod", "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.1.0\n")
	write(t, root, "workspace/app/main.go", "package main\n\nimport \"example.com/lib\"\n\nfunc main() { println(lib.Hello()) }\n")
	write(t, root, "workspace/unrelated/go.mod", "module example.com/unrelated\n\ngo 1.22\n")
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	gw := read(t, root, "workspace/../go.work")
	if !strings.Contains(gw, "use ./workspace/app") || !strings.Contains(gw, "use ./workspace/lib") || strings.Contains(gw, "unrelated") {
		t.Fatalf("go.work:\n%s", gw)
	}
	if _, err := exec.LookPath("go"); err == nil {
		c := exec.Command("go", "build", "./...")
		c.Dir = filepath.Join(root, "workspace/app")
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false", "GOTOOLCHAIN=local", "GOPROXY=off")
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, b)
		}
	}
	e, out = engine(t, root, false)
	must(t, e.Apply(), out)
	if strings.Contains(out.String(), "applied:") {
		t.Fatalf("not repeatable:\n%s", out)
	}
	e, out = engine(t, root, false)
	must(t, e.Restore(), out)
	if core.Exists(filepath.Join(root, "go.work")) {
		t.Fatal("go.work should be removed")
	}
}

func TestGoPreservesExistingWork(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a/go.mod", "module example.com/a\n\ngo 1.22\n\nrequire example.com/b v0.0.0\n")
	write(t, root, "b/go.mod", "module example.com/b\n\ngo 1.22\n")
	orig := "go 1.22\n\n// mine\nuse (\n\t./a\n)\n\nreplace example.com/x => ../x\n"
	write(t, root, "go.work", orig)
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	gw := read(t, root, "go.work")
	if !strings.HasPrefix(gw, orig) || !strings.Contains(gw, "use ./b") || strings.Count(gw, "./a") != 1 {
		t.Fatalf("go.work:\n%s", gw)
	}
	e, out = engine(t, root, false)
	must(t, e.Restore(), out)
	if read(t, root, "go.work") != orig {
		t.Fatalf("not restored:\n%s", read(t, root, "go.work"))
	}
}

// ---------- Rust ----------

func TestRustPatch(t *testing.T) {
	root := t.TempDir()
	write(t, root, "repos/x/core/Cargo.toml", "[package]\nname = \"core-lib\"\nversion = \"0.3.1\"\n")
	write(t, root, "repos/x/app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\ncore-lib = \"0.3\"\nserde = \"1\"\n")
	write(t, root, "repos/x/gitapp/Cargo.toml", "[package]\nname = \"gitapp\"\nversion = \"0.1.0\"\n\n[dependencies]\ncore-lib = { git = \"https://example.com/core.git\" }\n")
	write(t, root, "repos/x/old/Cargo.toml", "[package]\nname = \"old\"\nversion = \"0.1.0\"\n\n[dependencies]\ncore-lib = \"0.2\"\n")
	existing := "[build]\njobs = 2\n"
	write(t, root, "repos/x/app/.cargo/config.toml", existing)
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	cfg := read(t, root, "repos/x/app/.cargo/config.toml")
	if !strings.HasPrefix(cfg, existing) || !strings.Contains(cfg, "[patch.crates-io]") || !strings.Contains(cfg, "core-lib = { path = ") {
		t.Fatalf("config:\n%s", cfg)
	}
	git := read(t, root, "repos/x/gitapp/.cargo/config.toml")
	if !strings.Contains(git, `[patch."https://example.com/core.git"]`) {
		t.Fatalf("git config:\n%s", git)
	}
	if core.Exists(filepath.Join(root, "repos/x/old/.cargo")) || !strings.Contains(out.String(), "incompatible") {
		t.Fatalf("incompatible version must not be linked:\n%s", out)
	}
	e, out = engine(t, root, false)
	must(t, e.Apply(), out)
	if strings.Contains(out.String(), "applied:") {
		t.Fatalf("not repeatable:\n%s", out)
	}
	e, out = engine(t, root, false)
	must(t, e.Restore(), out)
	if read(t, root, "repos/x/app/.cargo/config.toml") != existing {
		t.Fatalf("not restored:\n%s", read(t, root, "repos/x/app/.cargo/config.toml"))
	}
	if core.Exists(filepath.Join(root, "repos/x/gitapp/.cargo")) {
		t.Fatal("created config not removed")
	}
}

func TestRustExistingPatchRefused(t *testing.T) {
	root := t.TempDir()
	write(t, root, "core/Cargo.toml", "[package]\nname = \"core-lib\"\nversion = \"0.3.1\"\n")
	write(t, root, "app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n[dependencies]\ncore-lib = \"0.3\"\n")
	write(t, root, "app/.cargo/config.toml", "[patch.crates-io]\nfoo = { path = \"../foo\" }\n")
	e, out := engine(t, root, false)
	if err := e.Apply(); err == nil {
		t.Fatalf("expected refusal:\n%s", out)
	}
}

// ---------- Python ----------

func TestPythonEditable(t *testing.T) {
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("uv not available")
	}
	root := t.TempDir()
	proj := func(name, deps string) string {
		return "[build-system]\nrequires = [\"setuptools\"]\nbuild-backend = \"setuptools.build_meta\"\n\n[project]\nname = \"" + name + "\"\nversion = \"1.0.0\"\ndependencies = [" + deps + "]\n"
	}
	write(t, root, "repos/p/my_lib/pyproject.toml", proj("my_lib", ""))
	write(t, root, "repos/p/my_lib/my_lib/__init__.py", "VALUE = 'local'\n")
	write(t, root, "repos/p/app/pyproject.toml", proj("app", `"My.Lib>=1.0,<2"`))
	write(t, root, "repos/p/app/app/__init__.py", "")
	write(t, root, "repos/p/noenv/pyproject.toml", proj("noenv", `"my-lib"`))
	app := filepath.Join(root, "repos/p/app")
	for _, args := range [][]string{{"venv", ".venv"}, {"pip", "install", "--python", ".venv/bin/python", "setuptools"}} {
		c := exec.Command("uv", args...)
		c.Dir = app
		if b, err := c.CombinedOutput(); err != nil {
			t.Skipf("cannot prepare venv: %v\n%s", err, b)
		}
	}
	t.Setenv("LINKDEX_PIP_ARGS", "--no-build-isolation")
	e, out := engine(t, root, false)
	must(t, e.Apply(), out)
	if !strings.Contains(out.String(), "no repository-local .venv") {
		t.Fatalf("missing venv skip:\n%s", out)
	}
	py := filepath.Join(app, ".venv/bin/python")
	b, err := exec.Command(py, "-c", "import my_lib;print(my_lib.VALUE)").CombinedOutput()
	if err != nil || strings.TrimSpace(string(b)) != "local" {
		t.Fatalf("import: %v %s", err, b)
	}
	e, out = engine(t, root, false)
	must(t, e.Status(), out)
	if !strings.Contains(out.String(), "linked ") {
		t.Fatalf("status:\n%s", out)
	}
	must(t, e.Restore(), out)
	if err := exec.Command(py, "-c", "import my_lib").Run(); err == nil {
		t.Fatal("still importable after restore")
	}
}

// ---------- Discovery ----------

func TestNestedPackagesAndDepth(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a/package.json", `{"name":"outer","version":"1.0.0"}`)
	write(t, root, "a/packages/inner/package.json", `{"name":"inner","version":"1.0.0"}`)
	write(t, root, "a/node_modules/dep/package.json", `{"name":"dep","version":"1.0.0"}`)
	write(t, root, "a/x/y/z/deep/package.json", `{"name":"deep","version":"1.0.0"}`)
	e, out := engine(t, root, false)
	must(t, e.Scan(), out)
	s := out.String()
	if !strings.Contains(s, "outer") || !strings.Contains(s, "inner") || strings.Contains(s, "dep 1.0.0") || strings.Contains(s, "deep") {
		t.Fatalf("discovery:\n%s", s)
	}
}
