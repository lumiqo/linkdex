package install

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, data string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// fixture creates a Git repository whose committed files are files.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q")
	for name, data := range files {
		writeFile(t, dir, name, data, 0o600)
	}
	mustGit(t, dir, "add", "--all")
	mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", "inputs")
	return dir
}

// isolatedPath makes only git (and tools the test writes) available.
func isolatedPath(t *testing.T) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return bin
}

func texts(results []Result) string {
	var out []string
	for _, r := range results {
		out = append(out, r.Text)
	}
	return strings.Join(out, "\n")
}

func TestInstall(t *testing.T) {
	cases := []struct {
		name, lock, lockData, pkg, cli, script, want string
		extra                                        map[string]string
		untracked                                    string
		fail                                         bool
	}{
		{name: "pnpm", lock: "pnpm-lock.yaml", pkg: `{"packageManager":"pnpm@10.0.0"}`, cli: "pnpm",
			script: `if [ "$1" = --version ]; then echo 10.0.0; else test "$*" = "install --frozen-lockfile"; fi`, want: "pnpm install --frozen-lockfile: succeeded"},
		{name: "npm", lock: "package-lock.json", pkg: "{}", cli: "npm",
			script: `test "$*" = ci`, want: "npm ci: succeeded"},
		{name: "shrinkwrap", lock: "npm-shrinkwrap.json", pkg: "{}", cli: "npm",
			script: `test "$*" = ci`, want: "npm ci: succeeded"},
		{name: "classic yarn", lock: "yarn.lock", lockData: "# generated\n# yarn lockfile v1\n", pkg: "{}", cli: "yarn",
			script: `if [ "$1" = --version ]; then echo 1.22.22; else test "$*" = "install --frozen-lockfile"; fi`, want: "yarn install --frozen-lockfile: succeeded"},
		{name: "modern yarn", lock: "yarn.lock", lockData: "# generated\n__metadata:\n", pkg: "{}", cli: "yarn",
			script: `if [ "$1" = --version ]; then echo 4.2.0; else test "$*" = "install --immutable"; fi`, want: "yarn install --immutable: succeeded"},
		{name: "bun text", lock: "bun.lock", pkg: "{}", cli: "bun",
			script: `test "$*" = "install --frozen-lockfile"`, want: "bun install --frozen-lockfile: succeeded"},
		{name: "bun binary", lock: "bun.lockb", pkg: "{}", cli: "bun",
			script: `test "$*" = "install --frozen-lockfile"`, want: "bun install --frozen-lockfile: succeeded"},
		{name: "independent languages", lock: "package-lock.json", pkg: "{}", cli: "npm",
			script: "exit 2", want: "uv sync --locked: succeeded", extra: map[string]string{"uv.lock": "", "pyproject.toml": ""}, fail: true},
		{name: "failed and redacted", lock: "package-lock.json", pkg: "{}", cli: "npm",
			script: `echo 'authentication failed for credential MAGICSECRET' >&2; exit 42`, want: "npm ci: failed (exit status 42) (authentication)", fail: true},
		{name: "CLI missing", lock: "package-lock.json", pkg: "{}", want: "npm ci: skipped (CLI unavailable)"},
		{name: "version mismatch", lock: "package-lock.json", pkg: `{"packageManager":"npm@10.0.0"}`, cli: "npm",
			script: `if [ "$1" = --version ]; then echo 9.0.0; else exit 97; fi`, want: "--version does not match"},
		{name: "manager mismatch", lock: "package-lock.json", pkg: `{"packageManager":"pnpm@10.0.0"}`, want: "conflicts with the lockfile"},
		{name: "conflict", lock: "package-lock.json", pkg: "{}", want: "conflicting root lockfiles", extra: map[string]string{"yarn.lock": ""}},
		{name: "untracked conflict", lock: "package-lock.json", pkg: "{}", want: "conflicting root lockfiles", untracked: "npm-shrinkwrap.json"},
		{name: "untracked lock", pkg: "{}", untracked: "package-lock.json"},
		{name: "missing manifest", lock: "package-lock.json", want: "requires a tracked regular package.json"},
		{name: "no root lock", pkg: "{}", extra: map[string]string{"requirements.txt": "example", "sub/package-lock.json": "", "sub/package.json": "{}"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := isolatedPath(t)
			files := map[string]string{}
			for name, contents := range tc.extra {
				files[name] = contents
			}
			if tc.lock != "" {
				files[tc.lock] = tc.lockData
			}
			if tc.pkg != "" {
				files["package.json"] = tc.pkg
			}
			dir := fixture(t, files)
			if tc.untracked != "" {
				writeFile(t, dir, tc.untracked, "", 0o600)
			}
			if tc.cli != "" {
				writeFile(t, bin, tc.cli, "#!/bin/sh\n"+tc.script+"\n", 0o700)
			}
			if _, ok := files["uv.lock"]; ok {
				writeFile(t, bin, "uv", "#!/bin/sh\ntest \"$*\" = 'sync --locked' && test \"$UV_PROJECT_ENVIRONMENT\" = \"$PWD/.venv\"\n", 0o700)
			}
			results, err := Run(context.Background(), dir, Options{RequireTracked: true})
			got := texts(results)
			if err != nil || !strings.Contains(got, tc.want) || (tc.want == "" && got != "") ||
				strings.Contains(got, "MAGICSECRET") || strings.Contains(got, "exit status 97") {
				t.Fatalf("result %q, error %v", got, err)
			}
			anyFailed := false
			for _, r := range results {
				anyFailed = anyFailed || r.Failed
			}
			if anyFailed != tc.fail {
				t.Fatalf("failed = %v, want %v: %q", anyFailed, tc.fail, got)
			}
			if tc.name == "independent languages" && !strings.Contains(got, "npm ci: failed") {
				t.Fatal(got)
			}
		})
	}
}

// Without RequireTracked every regular file counts, so a directory that is not
// a Git repository can be installed.
func TestInstallWithoutGit(t *testing.T) {
	bin := isolatedPath(t)
	dir := t.TempDir()
	writeFile(t, dir, "package.json", "{}", 0o600)
	writeFile(t, dir, "package-lock.json", "{}", 0o600)
	writeFile(t, bin, "npm", "#!/bin/sh\ntest \"$*\" = ci\n", 0o700)
	results, err := Run(context.Background(), dir, Options{})
	if err != nil || texts(results) != "npm ci: succeeded" {
		t.Fatalf("%q %v", texts(results), err)
	}
	// With the tracked requirement the same directory is not trusted.
	results, _ = Run(context.Background(), dir, Options{RequireTracked: true})
	if !strings.Contains(texts(results), "could not inspect") {
		t.Fatalf("%q", texts(results))
	}
	// A symlinked lockfile is never an input.
	if err := os.Remove(filepath.Join(dir, "package-lock.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("package.json", filepath.Join(dir, "package-lock.json")); err != nil {
		t.Fatal(err)
	}
	results, _ = Run(context.Background(), dir, Options{})
	if !strings.Contains(texts(results), "requires a tracked regular package-lock.json") {
		t.Fatalf("%q", texts(results))
	}
}

func TestDryRunDoesNotInstall(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{"package.json": "{}", "package-lock.json": ""})
	writeFile(t, bin, "npm", "#!/bin/sh\n: > launched\n", 0o700)
	results, err := Run(context.Background(), dir, Options{RequireTracked: true, DryRun: true})
	if err != nil || texts(results) != "npm ci: would run" {
		t.Fatalf("%q %v", texts(results), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "launched")); !os.IsNotExist(err) {
		t.Fatal("installer was launched")
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{"package.json": "{}", "package-lock.json": ""})
	// The pid file lets the test check that background children are stopped.
	writeFile(t, bin, "npm", "#!/bin/sh\n/bin/sleep 30 &\necho $! > sleep.pid\nwait\n", 0o700)
	alive := func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "sleep.pid"))
		if err != nil {
			return false
		}
		var pid int
		for _, c := range strings.TrimSpace(string(data)) {
			pid = pid*10 + int(c-'0')
		}
		return syscall.Kill(pid, 0) == nil
	}
	t.Run("timeout continues", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		results, err := Run(ctx, dir, Options{RequireTracked: true})
		if err != nil || !strings.Contains(texts(results), "npm ci: timed out") || !results[0].Failed {
			t.Fatalf("result %q, error %v", texts(results), err)
		}
		time.Sleep(100 * time.Millisecond)
		if alive() {
			t.Fatal("background child survived the timeout")
		}
	})
	t.Run("cancel stops children", func(t *testing.T) {
		os.Remove(filepath.Join(dir, "sleep.pid"))
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(time.Second); cancel() }()
		_, err := Run(ctx, dir, Options{RequireTracked: true})
		if err != context.Canceled {
			t.Fatalf("error %v", err)
		}
		time.Sleep(100 * time.Millisecond)
		if alive() {
			t.Fatal("background child survived cancellation")
		}
	})
}

func TestModifiedInputsAreRestored(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{"package.json": "{}", "package-lock.json": "locked"})
	writeFile(t, bin, "npm", "#!/bin/sh\n/bin/mkdir node_modules\necho modified > package-lock.json\n", 0o700)
	results, err := Run(context.Background(), dir, Options{RequireTracked: true})
	if err != nil || !strings.Contains(texts(results), "succeeded; restored modified package-lock.json") {
		t.Fatalf("%q %v", texts(results), err)
	}
	if status := mustGit(t, dir, "status", "--short"); strings.Contains(status, "package-lock") {
		t.Fatal(status)
	}
}

func TestOutputDirectoryMustBeDirectory(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{"package.json": "{}", "package-lock.json": ""})
	writeFile(t, bin, "npm", "#!/bin/sh\n: > launched\n", 0o700)
	if err := os.Symlink("/", filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	results, _ := Run(context.Background(), dir, Options{RequireTracked: true})
	if !strings.Contains(texts(results), "node_modules is not a directory") {
		t.Fatalf("%q", texts(results))
	}
}

func TestCorepackWhenIntegrityIsPinned(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{
		"package.json":   `{"packageManager":"pnpm@10.0.0+sha512.abc"}`,
		"pnpm-lock.yaml": "",
	})
	writeFile(t, bin, "corepack", `#!/bin/sh
if [ "$2" = --version ]; then echo 10.0.0; exit 0; fi
test "$*" = "pnpm install --frozen-lockfile" && test "$COREPACK_ENABLE_STRICT" = 1 && test "$COREPACK_ENABLE_AUTO_PIN" = 0
`, 0o700)
	results, err := Run(context.Background(), dir, Options{RequireTracked: true})
	if err != nil || texts(results) != "corepack pnpm install --frozen-lockfile: succeeded" {
		t.Fatalf("%q %v", texts(results), err)
	}
	// Bun cannot verify an integrity pin.
	dir = fixture(t, map[string]string{"package.json": `{"packageManager":"bun@1.1.0+sha512.abc"}`, "bun.lock": ""})
	results, _ = Run(context.Background(), dir, Options{RequireTracked: true})
	if !strings.Contains(texts(results), "cannot verify the declared package manager integrity") {
		t.Fatalf("%q", texts(results))
	}
}

func TestToolEnvironment(t *testing.T) {
	bin := isolatedPath(t)
	dir := fixture(t, map[string]string{"package.json": "{}", "pnpm-lock.yaml": ""})
	writeFile(t, bin, "pnpm", `#!/bin/sh
test "$CI" = true && test "$pnpm_config_lockfile_dir" = "$PWD" && test "$npm_config_lockfile_dir" = "$PWD" &&
test "$pnpm_config_enable_global_virtual_store" = false && test "$GIT_TERMINAL_PROMPT" = 0
`, 0o700)
	results, err := Run(context.Background(), dir, Options{RequireTracked: true})
	if err != nil || texts(results) != "pnpm install --frozen-lockfile: succeeded" {
		t.Fatalf("%q %v", texts(results), err)
	}
}
