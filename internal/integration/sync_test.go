package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeNPM installs a stand-in `npm ci` that behaves like the real one: it
// deletes node_modules (links included) and installs the registry copy.
func fakeNPM(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	write(t, bin, "npm", "#!/bin/sh\nrm -rf node_modules\nmkdir -p node_modules/lib\necho registry > node_modules/lib/origin\n"+
		"echo \"$PWD\" >> \"$LINKDEX_TEST_LOG\"\n")
	if err := os.Chmod(filepath.Join(bin, "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func memberFixture(t *testing.T, root string) {
	pkg := func(name, deps string) string {
		return `{"name":"` + name + `","version":"1.0.0","dependencies":{` + deps + `}}`
	}
	write(t, root, "repo-a/package.json", pkg("app-a", `"lib":"^1.0.0"`))
	write(t, root, "repo-a/package-lock.json", "{}")
	write(t, root, "repo-b/package.json", pkg("lib", ""))
	write(t, root, "repo-b/package-lock.json", "{}")
	write(t, root, "repo-c/package.json", pkg("app-c", `"lib":"^1.0.0"`))
	write(t, root, "repo-c/package-lock.json", "{}")
	write(t, root, "repo-c/node_modules/lib/origin", "registry\n")
}

func TestMembersAndTargets(t *testing.T) {
	fakeNPM(t)
	root := t.TempDir()
	log := filepath.Join(root, "installs.log")
	t.Setenv("LINKDEX_TEST_LOG", log)
	memberFixture(t, filepath.Join(root, "ws"))
	e, out := engine(t, filepath.Join(root, "ws"), false)
	ws := e.Opts.Root
	e.Opts.Members = []string{filepath.Join(ws, "repo-a"), filepath.Join(ws, "repo-b"), filepath.Join(ws, "repo-c")}
	e.Opts.Targets = []string{filepath.Join(ws, "repo-a")}
	// Only the target is installed; the read-only provider b is discovered and linked to.
	if err := e.Sync(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	resolves(t, filepath.Join(ws, "repo-a/node_modules/lib"), filepath.Join(ws, "repo-b"))
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != filepath.Join(ws, "repo-a") {
		t.Fatalf("installed in %q", b)
	}
	if read(t, ws, "repo-c/node_modules/lib/origin") != "registry\n" {
		t.Fatal("non-target consumer was modified")
	}
	if _, err := os.Lstat(filepath.Join(ws, "repo-b/node_modules")); err == nil {
		t.Fatal("provider was modified")
	}
	if !strings.Contains(out.String(), "install:   repo-a: npm ci: succeeded") {
		t.Fatalf("report:\n%s", out)
	}
}

func TestSyncIsRepeatableAfterReinstall(t *testing.T) {
	fakeNPM(t)
	root := t.TempDir()
	t.Setenv("LINKDEX_TEST_LOG", filepath.Join(root, "installs.log"))
	memberFixture(t, filepath.Join(root, "ws"))
	run := func() string {
		e, out := engine(t, filepath.Join(root, "ws"), false)
		e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "repo-a")}
		if err := e.Sync(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out.String()
	}
	for i := 0; i < 3; i++ {
		out := run()
		ws, _ := filepath.EvalSymlinks(filepath.Join(root, "ws"))
		resolves(t, filepath.Join(ws, "repo-a/node_modules/lib"), filepath.Join(ws, "repo-b"))
		// The reinstall removed the link, so every run links again.
		if !strings.Contains(out, "applied:   [node]") {
			t.Fatalf("run %d did not link:\n%s", i, out)
		}
	}
	// Only the freshest registry install is kept as the backup.
	e, out := engine(t, filepath.Join(root, "ws"), false)
	must(t, e.Restore(), out)
	if read(t, e.Opts.Root, "repo-a/node_modules/lib/origin") != "registry\n" {
		t.Fatal("registry install not restored")
	}
	// A plain apply right after sync changes nothing.
	run()
	e, out = engine(t, filepath.Join(root, "ws"), false)
	e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "repo-a")}
	must(t, e.Apply(), out)
	if strings.Contains(out.String(), "applied:") {
		t.Fatalf("apply after sync is not idempotent:\n%s", out)
	}
}

func TestInstallTimeoutBudget(t *testing.T) {
	bin := t.TempDir()
	write(t, bin, "npm", "#!/bin/sh\nsleep 30\n")
	if err := os.Chmod(filepath.Join(bin, "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	memberFixture(t, root)
	e, out := engine(t, root, false)
	e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "repo-a"), filepath.Join(e.Opts.Root, "repo-c")}
	e.Opts.Timeout = time.Second
	start := time.Now()
	err := e.Sync(context.Background())
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err %v after %v\n%s", err, time.Since(start), out)
	}
	if !strings.Contains(out.String(), "npm ci: timed out") || !strings.Contains(out.String(), "repo-c: skipped (setup time budget exhausted)") ||
		strings.Contains(out.String(), "applied:") {
		t.Fatalf("report:\n%s", out)
	}
}

func TestPorcelainReport(t *testing.T) {
	fakeNPM(t)
	root := t.TempDir()
	t.Setenv("LINKDEX_TEST_LOG", filepath.Join(root, "installs.log"))
	memberFixture(t, filepath.Join(root, "ws"))
	e, out := engine(t, filepath.Join(root, "ws"), false)
	a := filepath.Join(e.Opts.Root, "repo-a")
	e.Opts.Targets = []string{a}
	e.Opts.Porcelain = true
	must(t, e.Install(context.Background()), out)
	if out.String() != "install\t"+a+"\tnpm ci: succeeded\n" {
		t.Fatalf("%q", out)
	}
}

// ---------- real package managers ----------

func network(t *testing.T) {
	t.Helper()
	if os.Getenv("LINKDEX_NO_NETWORK") != "" {
		t.Skip("network tests disabled")
	}
}

func TestRealNPMSync(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm not available")
	}
	network(t)
	root := t.TempDir()
	write(t, root, "lib/package.json", `{"name":"is-number","version":"7.0.0","main":"index.js"}`)
	write(t, root, "lib/index.js", `module.exports = "local"`)
	write(t, root, "app/package.json", `{"name":"app","version":"1.0.0","dependencies":{"is-number":"^7.0.0"}}`)
	lock := exec.Command("npm", "install", "--package-lock-only", "--ignore-scripts")
	lock.Dir = filepath.Join(root, "app")
	if b, err := lock.CombinedOutput(); err != nil {
		t.Skipf("cannot create lockfile: %v\n%s", err, b)
	}
	for i := 0; i < 2; i++ {
		e, out := engine(t, root, false)
		e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "app")}
		if err := e.Sync(context.Background()); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
		if !strings.Contains(out.String(), "npm ci: succeeded") || !strings.Contains(out.String(), "applied:   [node]") {
			t.Fatalf("run %d:\n%s", i, out)
		}
		resolves(t, filepath.Join(e.Opts.Root, "app/node_modules/is-number"), filepath.Join(e.Opts.Root, "lib"))
		c := exec.Command("node", "-e", `console.log(require("is-number"))`)
		c.Dir = filepath.Join(root, "app")
		if _, err := exec.LookPath("node"); err == nil {
			if b, err := c.CombinedOutput(); err != nil || strings.TrimSpace(string(b)) != "local" {
				t.Fatalf("node resolved %q: %v", b, err)
			}
		}
	}
	if read(t, root, "app/package.json") != `{"name":"app","version":"1.0.0","dependencies":{"is-number":"^7.0.0"}}` {
		t.Fatal("manifest changed")
	}
}

func TestRealUVSync(t *testing.T) {
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("uv not available")
	}
	network(t)
	root := t.TempDir()
	write(t, root, "lib/pyproject.toml", "[build-system]\nrequires = [\"setuptools\"]\nbuild-backend = \"setuptools.build_meta\"\n\n[project]\nname = \"six\"\nversion = \"1.16.0\"\n")
	write(t, root, "lib/six/__init__.py", "VALUE = 'local'\n")
	write(t, root, "app/pyproject.toml", "[project]\nname = \"app\"\nversion = \"1.0.0\"\nrequires-python = \">=3.9\"\ndependencies = [\"six>=1.16\"]\n")
	lock := exec.Command("uv", "lock")
	lock.Dir = filepath.Join(root, "app")
	if b, err := lock.CombinedOutput(); err != nil {
		t.Skipf("cannot create lockfile: %v\n%s", err, b)
	}
	app := filepath.Join(root, "app")
	for i := 0; i < 2; i++ {
		e, out := engine(t, root, false)
		e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "app")}
		if err := e.Sync(context.Background()); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
		if !strings.Contains(out.String(), "uv sync --locked: succeeded") {
			t.Fatalf("run %d:\n%s", i, out)
		}
		b, err := exec.Command(filepath.Join(app, ".venv/bin/python"), "-c", "import six;print(six.VALUE)").CombinedOutput()
		if err != nil || strings.TrimSpace(string(b)) != "local" {
			t.Fatalf("run %d import: %v %s\n%s", i, err, b, out)
		}
	}
}

func TestRealPNPMSync(t *testing.T) {
	if _, err := exec.LookPath("pnpm"); err != nil {
		t.Skip("pnpm not available")
	}
	network(t)
	root := t.TempDir()
	write(t, root, "lib/package.json", `{"name":"is-number","version":"7.0.0","main":"index.js"}`)
	write(t, root, "lib/index.js", `module.exports = "local"`)
	write(t, root, "app/package.json", `{"name":"app","version":"1.0.0","dependencies":{"is-number":"^7.0.0"}}`)
	lock := exec.Command("pnpm", "install", "--lockfile-only")
	lock.Dir = filepath.Join(root, "app")
	if b, err := lock.CombinedOutput(); err != nil {
		t.Skipf("cannot create lockfile: %v\n%s", err, b)
	}
	for i := 0; i < 2; i++ {
		e, out := engine(t, root, false)
		e.Opts.Targets = []string{filepath.Join(e.Opts.Root, "app")}
		if err := e.Sync(context.Background()); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
		if !strings.Contains(out.String(), "pnpm install --frozen-lockfile: succeeded") {
			t.Fatalf("run %d:\n%s", i, out)
		}
		resolves(t, filepath.Join(e.Opts.Root, "app/node_modules/is-number"), filepath.Join(e.Opts.Root, "lib"))
	}
	e, out := engine(t, root, false)
	must(t, e.Restore(), out)
}
