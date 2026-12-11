// Command linkdex links local development dependencies across repositories.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lumiqo/linkdex/internal/adapters/golang"
	"github.com/lumiqo/linkdex/internal/adapters/node"
	"github.com/lumiqo/linkdex/internal/adapters/python"
	"github.com/lumiqo/linkdex/internal/adapters/rust"
	"github.com/lumiqo/linkdex/internal/core"
)

const usage = `linkdex - connect local repositories' development dependencies

Usage: linkdex <scan|apply|status|restore> [options]

Options:
  --root DIR     workspace root (default: current directory)
  --depth N      maximum directory depth below root to search (default 3)
  -n, --dry-run  show what would happen without changing anything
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
	root := fs.String("root", ".", "workspace root")
	depth := fs.Int("depth", 3, "maximum depth")
	dry := fs.Bool("dry-run", false, "dry run")
	fs.BoolVar(dry, "n", false, "dry run")
	_ = fs.Parse(os.Args[2:])
	abs, err := filepath.Abs(*root)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	e := &core.Engine{
		Opts:     core.Options{Root: abs, Depth: *depth, DryRun: *dry, Out: os.Stdout},
		Adapters: []core.Adapter{golang.New(), rust.New(), python.New(), node.New()},
	}
	switch cmd {
	case "scan":
		err = e.Scan()
	case "apply":
		err = e.Apply()
	case "status":
		err = e.Status()
	case "restore":
		err = e.Restore()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "linkdex:", err)
		os.Exit(1)
	}
}
