// Command linkdex links local development dependencies across repositories.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lumiqo/linkdex/internal/adapters/golang"
	"github.com/lumiqo/linkdex/internal/adapters/node"
	"github.com/lumiqo/linkdex/internal/adapters/python"
	"github.com/lumiqo/linkdex/internal/adapters/rust"
	"github.com/lumiqo/linkdex/internal/core"
)

const usage = `linkdex - connect local repositories' development dependencies

Usage: linkdex <scan|apply|status|restore|install|sync> [options]

Commands:
  scan      discover packages, matches and the plan
  apply     create the links (repeatable; repairs drift)
  status    linked / drifted / pending
  restore   undo everything recorded
  install   lockfile-based dependency install (npm ci, pnpm/yarn/bun frozen
            install, uv sync --locked) in each target directory
  sync      install, then apply (re-run it after any package installation)

Options:
  --root DIR       workspace root: state and go.work live here (default: current directory)
  --depth N        maximum directory depth below root/member to search (default 3)
  --member DIR     search this directory instead of --root (repeatable)
  --target DIR     directory that may be modified (repeatable): only packages inside
                   are linked as consumers and install runs in exactly these
                   directories. Other discovered packages remain link providers.
                   Default: install in members (or every discovered package),
                   link every consumer
  --skip-lang L    ignore language L: go, rust, python, node (repeatable, or comma list)
  --python EXE     Python executable to link into (default: <consumer>/.venv)
  --python-mode M  editable (default: pip install -e) or path (managed .pth file)
  --timeout D      time budget of the install phase, e.g. 2m (default: none)
  --require-tracked  trust only Git-tracked manifests/lockfiles for install
  --porcelain      print install results as "install<TAB>dir<TAB>result"
  -n, --dry-run    show what would happen without changing anything
`

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Print(usage)
		if len(os.Args) < 2 {
			os.Exit(2)
		}
		return
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	root := fs.String("root", ".", "workspace root")
	depth := fs.Int("depth", 3, "maximum depth")
	dry := fs.Bool("dry-run", false, "dry run")
	fs.BoolVar(dry, "n", false, "dry run")
	timeout := fs.Duration("timeout", 0, "install time budget")
	tracked := fs.Bool("require-tracked", false, "trust only Git-tracked install inputs")
	porcelain := fs.Bool("porcelain", false, "machine-readable install results")
	var members, targets, skip multiFlag
	fs.Var(&members, "member", "directory to search (repeatable)")
	fs.Var(&targets, "target", "directory that may be modified (repeatable)")
	fs.Var(&skip, "skip-lang", "language to ignore (repeatable)")
	pyExe := fs.String("python", "", "python executable")
	pyMode := fs.String("python-mode", "", "editable or path")
	_ = fs.Parse(os.Args[2:])
	if *pyExe != "" {
		os.Setenv(python.EnvPython, *pyExe)
	}
	if *pyMode != "" {
		os.Setenv(python.EnvMode, *pyMode)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n\n%s", fs.Arg(0), usage)
		os.Exit(2)
	}
	abs, err := resolve(*root)
	var memberDirs, targetDirs []string
	for i := 0; err == nil && i < len(members); i++ {
		var d string
		d, err = resolve(members[i])
		memberDirs = append(memberDirs, d)
	}
	for i := 0; err == nil && i < len(targets); i++ {
		var d string
		d, err = resolve(targets[i])
		targetDirs = append(targetDirs, d)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	skipped := map[string]bool{}
	for _, l := range skip {
		skipped[l] = true
	}
	var adapters []core.Adapter
	for _, a := range []core.Adapter{golang.New(), rust.New(), python.New(), node.New()} {
		if !skipped[a.Lang()] {
			adapters = append(adapters, a)
		}
	}
	e := &core.Engine{
		Opts: core.Options{Root: abs, Depth: *depth, DryRun: *dry, Out: os.Stdout,
			Members: memberDirs, Targets: targetDirs, Timeout: *timeout,
			RequireTracked: *tracked, Porcelain: *porcelain},
		Adapters: adapters,
	}
	// SIGINT/SIGTERM stop running installers (and their children) cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "scan":
		err = e.Scan()
	case "apply":
		err = e.Apply()
	case "status":
		err = e.Status()
	case "restore":
		err = e.Restore()
	case "install":
		err = e.Install(ctx)
	case "sync":
		err = e.Sync(ctx)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "linkdex:", err)
		os.Exit(1)
	}
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

func resolve(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	return abs, err
}
