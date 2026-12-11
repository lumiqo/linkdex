package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/lumiqo/linkdex/internal/install"
)

// ErrBudget reports that the install time budget ran out.
var ErrBudget = errors.New("install time budget exhausted")

// installDirs are the directories dependencies are installed into: the
// explicit targets, else the explicit members, else every discovered package
// directory.
func (e *Engine) installDirs() ([]string, error) {
	dirs := e.Opts.Targets
	if len(dirs) == 0 {
		dirs = e.Opts.Members
	}
	if len(dirs) == 0 {
		p, err := e.Discover()
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, pkg := range p.Packages {
			if !seen[pkg.Dir] {
				seen[pkg.Dir] = true
				dirs = append(dirs, pkg.Dir)
			}
		}
		sort.Strings(dirs)
	}
	return dirs, nil
}

// Install runs the lockfile-based dependency installation. Failures of one
// directory do not stop the others; they are reported and counted.
func (e *Engine) Install(ctx context.Context) error {
	dirs, err := e.installDirs()
	if err != nil {
		return err
	}
	if e.Opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.Opts.Timeout)
		defer cancel()
	}
	report := func(dir, text string) {
		if e.Opts.Porcelain {
			e.printf("install\t%s\t%s\n", dir, text)
		} else {
			e.printf("install:   %s: %s\n", Rel(e.Opts.Root, dir), text)
		}
	}
	failures := 0
	for i, dir := range dirs {
		if ctx.Err() != nil {
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			for _, rest := range dirs[i:] {
				report(rest, "skipped (setup time budget exhausted)")
			}
			return ErrBudget
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			report(dir, "skipped (not a directory)")
			continue
		}
		results, err := install.Run(ctx, dir, install.Options{RequireTracked: e.Opts.RequireTracked, DryRun: e.Opts.DryRun})
		for _, r := range results {
			report(dir, r.Text)
			if r.Failed {
				failures++
			}
		}
		if err != nil {
			return err
		}
	}
	if failures > 0 {
		return fmt.Errorf("%d install(s) failed", failures)
	}
	return nil
}

// Sync installs, then applies. Links are applied even when an install failed
// (other directories may be fine) but not after cancellation or an exhausted
// time budget. Both failures are reported together.
func (e *Engine) Sync(ctx context.Context) error {
	installErr := e.Install(ctx)
	if ctx.Err() != nil || errors.Is(installErr, ErrBudget) {
		return installErr
	}
	if applyErr := e.Apply(); applyErr != nil {
		return errors.Join(installErr, applyErr)
	}
	return installErr
}
