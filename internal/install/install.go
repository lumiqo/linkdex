// Package install runs the lockfile-based dependency installation of a
// repository directory (npm, pnpm, Yarn, Bun and uv). It never resolves new
// versions: every command is a frozen/locked install of a committed lockfile.
package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Options select how strictly inputs are verified.
type Options struct {
	// RequireTracked accepts only regular files that are tracked by Git (and
	// not in a merge conflict) as installer inputs. Without it every regular
	// file that exists counts.
	RequireTracked bool
	// DryRun reports the command that would run and changes nothing.
	DryRun bool
}

// Result is the outcome of one installer. Skipped installers are not failures.
type Result struct {
	Text   string
	Failed bool
}

type installer struct {
	lock, tool string
	args       []string
}

var nodeInstallers = []installer{
	{"pnpm-lock.yaml", "pnpm", []string{"install", "--frozen-lockfile"}},
	{"package-lock.json", "npm", []string{"ci"}},
	{"npm-shrinkwrap.json", "npm", []string{"ci"}},
	{"yarn.lock", "yarn", []string{"install", "--immutable"}},
	{"bun.lock", "bun", []string{"install", "--frozen-lockfile"}},
	{"bun.lockb", "bun", []string{"install", "--frozen-lockfile"}},
}

var uvInstaller = installer{"uv.lock", "uv", []string{"sync", "--locked"}}

type inputFile struct {
	name string
	data []byte
	mode os.FileMode
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func inputNames() []string {
	names := []string{"package.json", "pyproject.toml", uvInstaller.lock}
	for _, plan := range nodeInstallers {
		names = append(names, plan.lock)
	}
	return names
}

// trackedFiles maps every installer input present in dir to whether it is a
// usable regular file. Presence in the map is what lockfile detection uses.
func trackedFiles(ctx context.Context, dir string, requireTracked bool) (map[string]bool, error) {
	tracked := map[string]bool{}
	if !requireTracked {
		for _, name := range inputNames() {
			if info, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				tracked[name] = info.Mode().IsRegular()
			}
		}
		return tracked, nil
	}
	index, err := git(ctx, dir, append([]string{"ls-files", "--stage", "-z", "--"}, inputNames()...)...)
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(strings.TrimSuffix(index, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, _ := strings.Cut(entry, "\t")
		if strings.Contains(name, "/") {
			continue
		}
		fields := strings.Fields(meta)
		// An unresolved merge, symlink or submodule is not an install input.
		tracked[name] = len(fields) == 3 && fields[2] == "0" &&
			(fields[0] == "100644" || fields[0] == "100755")
	}
	return tracked, nil
}

func readInput(dir, name string, tracked map[string]bool) (inputFile, error) {
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil || !tracked[name] || !info.Mode().IsRegular() {
		return inputFile{}, errors.New("requires a tracked regular " + name)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return inputFile{}, errors.New("could not read " + name)
	}
	return inputFile{name, data, info.Mode().Perm()}, nil
}

// Include unexpected root lockfiles in conflict detection so a package manager
// cannot silently pick an untracked lockfile over the tracked one.
func nodePlan(dir string, tracked map[string]bool) (installer, string) {
	var selected installer
	count := 0
	for _, plan := range nodeInstallers {
		_, inIndex := tracked[plan.lock]
		_, err := os.Lstat(filepath.Join(dir, plan.lock))
		if inIndex {
			selected = plan
		}
		if inIndex || !os.IsNotExist(err) {
			count++
		}
	}
	if selected.lock == "" {
		return installer{}, ""
	}
	if count > 1 {
		return installer{}, "Node.js skipped (conflicting root lockfiles)"
	}
	return selected, ""
}

var exactManagerVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

type manager struct {
	version, integrity, yarn string
}

func nodeOptions(plan *installer, manifest, lock []byte) (manager, error) {
	var pkg struct {
		PackageManager *string `json:"packageManager"`
		DevEngines     struct {
			PackageManager json.RawMessage `json:"packageManager"`
		} `json:"devEngines"`
	}
	if !bytes.HasPrefix(bytes.TrimSpace(manifest), []byte("{")) || json.Unmarshal(manifest, &pkg) != nil {
		return manager{}, errors.New("invalid package.json")
	}
	var m manager
	if pkg.PackageManager != nil {
		name, pin, ok := strings.Cut(*pkg.PackageManager, "@")
		if !ok || name != plan.tool || !exactManagerVersion.MatchString(pin) {
			return manager{}, errors.New("packageManager is unsupported or conflicts with the lockfile")
		}
		m.version, m.integrity, _ = strings.Cut(pin, "+")
	}
	if raw := pkg.DevEngines.PackageManager; len(raw) > 0 {
		var dev struct{ Name, Version string }
		if json.Unmarshal(raw, &dev) != nil || dev.Name != plan.tool ||
			(dev.Version != "" && !exactManagerVersion.MatchString(dev.Version)) {
			return manager{}, errors.New("devEngines.packageManager is unsupported or conflicts with the lockfile")
		}
		if dev.Version != "" {
			pin, hash, _ := strings.Cut(dev.Version, "+")
			if m.version != "" && (m.version != pin || (hash != "" && m.integrity != hash)) {
				return manager{}, errors.New("package manager declarations disagree")
			}
			m.version = pin
			if hash != "" {
				m.integrity = hash
			}
		}
	}
	if plan.tool == "yarn" {
		var classic, modern bool
		for line := range bytes.SplitSeq(lock, []byte("\n")) {
			switch string(bytes.TrimRight(line, "\r \t")) {
			case "# yarn lockfile v1":
				classic = true
			case "__metadata:":
				modern = true
			}
		}
		if classic == modern || (m.version != "" && classic != strings.HasPrefix(m.version, "1.")) {
			return manager{}, errors.New("Yarn generation is ambiguous or conflicts with the lockfile")
		}
		if classic {
			plan.args = []string{"install", "--frozen-lockfile"}
			m.yarn = "classic"
		} else {
			m.yarn = "modern"
		}
	}
	return m, nil
}

func newCommand(ctx context.Context, dir, tool string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CI=true", "GIT_TERMINAL_PROMPT=0",
		"COREPACK_ENABLE_AUTO_PIN=0", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0",
		"COREPACK_ENABLE_PROJECT_SPEC=1", "COREPACK_ENABLE_STRICT=1")
	switch tool {
	case "uv":
		cmd.Env = append(cmd.Env, "UV_PROJECT="+dir, "UV_PROJECT_ENVIRONMENT="+filepath.Join(dir, ".venv"), "UV_NO_ACTIVE=true")
	case "npm":
		cmd.Env = append(cmd.Env, "npm_config_global=false", "npm_config_prefix="+dir)
	case "pnpm":
		// pnpm 11 moved its environment settings from npm_config_ to pnpm_config_.
		for _, prefix := range []string{"npm_config_", "pnpm_config_"} {
			cmd.Env = append(cmd.Env, prefix+"global=false", prefix+"git_branch_lockfile=false",
				prefix+"lockfile_dir="+dir, prefix+"modules_dir=node_modules",
				prefix+"virtual_store_dir=node_modules/.pnpm", prefix+"enable_global_virtual_store=false")
		}
	}
	setGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = time.Second
	return cmd
}

// execute runs cmd to completion. A non-nil error means the whole run was
// cancelled; command failures are reported as text.
func execute(ctx context.Context, cmd *exec.Cmd) (string, error) {
	err := cmd.Run()
	if cmd.Process != nil {
		_ = killGroup(cmd) // background children must not outlive the installer
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timed out", nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case cmd.ProcessState != nil && !cmd.ProcessState.Success():
		return fmt.Sprintf("failed (exit status %d)", cmd.ProcessState.ExitCode()), nil
	case err != nil:
		return "could not run to completion", nil
	default:
		return "succeeded", nil
	}
}

// Only a version token of bounded size is retained.
type versionOutput struct{ data []byte }

func (v *versionOutput) Write(p []byte) (int, error) {
	if len(v.data) <= 256 {
		v.data = append(v.data, p[:min(len(p), 257-len(v.data))]...)
	}
	return len(p), nil
}

func verifyVersion(ctx context.Context, dir, tool string, prefix []string, m manager) (string, error) {
	args := append(append([]string{}, prefix...), "--version")
	cmd := newCommand(ctx, dir, tool, args)
	var out versionOutput
	cmd.Stdout = &out
	result, err := execute(ctx, cmd)
	if err != nil {
		return "", err
	}
	if result != "succeeded" {
		return strings.Join(args, " ") + " " + result, nil
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(out.data)), "+")
	if len(out.data) > 256 || !exactManagerVersion.MatchString(version) ||
		(m.version != "" && version != m.version) ||
		(m.yarn != "" && (m.yarn == "classic") != strings.HasPrefix(version, "1.")) {
		return strings.Join(args, " ") + " does not match the declared version or lockfile generation", nil
	}
	return "", nil
}

func failed(text string) bool {
	return strings.Contains(text, ": failed") || strings.Contains(text, ": timed out") ||
		strings.Contains(text, ": could not run")
}

func installOne(ctx context.Context, dir string, plan installer, tracked map[string]bool, o Options) (string, error) {
	manifestName := "package.json"
	if plan.tool == "uv" {
		manifestName = "pyproject.toml"
	}
	manifest, err := readInput(dir, manifestName, tracked)
	if err != nil {
		return plan.tool + " skipped (" + err.Error() + ")", nil
	}
	lockfile, err := readInput(dir, plan.lock, tracked)
	if err != nil {
		return plan.tool + " skipped (" + err.Error() + ")", nil
	}
	var m manager
	if plan.tool != "uv" {
		m, err = nodeOptions(&plan, manifest.data, lockfile.data)
		if err != nil {
			return plan.tool + " skipped (" + err.Error() + ")", nil
		}
	}
	prefix := []string{plan.tool}
	if m.integrity != "" {
		if plan.tool == "bun" {
			return "bun skipped (cannot verify the declared package manager integrity)", nil
		}
		prefix = []string{"corepack", plan.tool}
	}
	args := append(append([]string{}, prefix...), plan.args...)
	command := strings.Join(args, " ")
	if _, err := exec.LookPath(prefix[0]); err != nil {
		return command + ": skipped (CLI unavailable)", nil
	}
	outputDir := "node_modules"
	if plan.tool == "uv" {
		outputDir = ".venv"
	}
	if info, err := os.Lstat(filepath.Join(dir, outputDir)); !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
		return command + ": skipped (" + outputDir + " is not a directory)", nil
	}
	if o.DryRun {
		return command + ": would run", nil
	}
	// The installer must not leave modified inputs behind.
	protected := []inputFile{manifest, lockfile}
	for _, name := range slices.Sorted(maps.Keys(tracked)) {
		if name == manifest.name || name == lockfile.name {
			continue
		}
		if file, err := readInput(dir, name, tracked); err == nil {
			protected = append(protected, file)
		}
	}
	result := ""
	if m.version != "" || m.yarn != "" {
		result, err = verifyVersion(ctx, dir, plan.tool, prefix, m)
		if result != "" {
			result = "skipped (" + result + ")"
		}
	}
	if err == nil && result == "" {
		cmd := newCommand(ctx, dir, plan.tool, args)
		diag := &diagnostic{}
		cmd.Stdout, cmd.Stderr = diag, diag
		result, err = execute(ctx, cmd)
		if summary := diag.Summary(); result != "succeeded" && summary != "" {
			result += " (" + summary + ")"
		}
	}
	if err != nil {
		return "", err
	}
	for _, file := range protected {
		changed, restoreErr := restoreInput(dir, file)
		if restoreErr != nil {
			return "", restoreErr
		}
		if changed {
			result += "; restored modified " + file.name
		}
	}
	return command + ": " + result, nil
}

func restoreInput(dir string, file inputFile) (bool, error) {
	path := filepath.Join(dir, file.name)
	info, err := os.Lstat(path)
	if err == nil && info.Mode().IsRegular() && info.Mode().Perm() == file.mode {
		if data, err := os.ReadFile(path); err == nil && bytes.Equal(data, file.data) {
			return false, nil
		}
	}
	tmp, err := os.CreateTemp(dir, ".linkdex-input-*")
	if err == nil {
		defer os.Remove(tmp.Name())
		_, err = tmp.Write(file.data)
		if err == nil {
			err = tmp.Chmod(file.mode)
		}
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), path)
		}
	}
	if err != nil {
		return false, errors.New("could not restore dependency input " + file.name)
	}
	return true, nil
}

// Run installs the locked dependencies of dir: one Node.js installer chosen by
// the root lockfile and uv for uv.lock, independently of each other. Nothing is
// reported for languages without a root lockfile. A non-nil error means the
// run was cancelled; the results gathered so far are still returned.
func Run(ctx context.Context, dir string, o Options) ([]Result, error) {
	tracked, err := trackedFiles(ctx, dir, o.RequireTracked)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []Result{{Text: "skipped (could not inspect tracked files)"}}, nil
	}
	var results []Result
	node, notice := nodePlan(dir, tracked)
	if notice != "" {
		results = append(results, Result{Text: notice})
	}
	for _, plan := range []installer{node, uvInstaller} {
		if _, ok := tracked[plan.lock]; !ok {
			continue
		}
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return results, ctx.Err()
		}
		if ctx.Err() != nil {
			results = append(results, Result{Text: plan.tool + " skipped (setup time budget exhausted)"})
			continue
		}
		text, err := installOne(ctx, dir, plan, tracked, o)
		if err != nil {
			return results, err
		}
		results = append(results, Result{Text: text, Failed: failed(text)})
	}
	return results, nil
}
