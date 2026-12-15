# linkdex

A standalone Go CLI that connects the development dependencies of several local
repositories/packages — without publishing them and without a monorepo. It has no
dependency on any other tooling.

```
linkdex scan    [--root DIR] [--depth N]            # discover packages, matches, plan
linkdex apply   [--root DIR] [--depth N] [-n]       # create the links (repeatable)
linkdex status  [--root DIR] [--depth N]            # linked / drifted / pending
linkdex restore [--root DIR] [--depth N] [-n]       # undo everything recorded
linkdex install [--root DIR] [--target DIR]...      # lockfile-based dependency install
linkdex sync    [--root DIR] [--target DIR]...      # install, then apply
```

`--root` defaults to the current directory, `--depth` (default 3) is how many
directory levels below the root are searched, `-n/--dry-run` shows the plan and changes nothing.

Further options (all commands): `--member DIR` (repeatable), `--target DIR` (repeatable),
`--skip-lang LANG` (repeatable or comma list), and for install/sync `--timeout D`,
`--require-tracked`, `--porcelain`. See [Installing dependencies](#installing-dependencies-install-and-sync)
and [Workspace members and targets](#workspace-members-and-targets).

Build: `go build -o linkdex ./cmd/linkdex` · Test: `go test ./...`

## Installing dependencies (`install` and `sync`)

`linkdex install` runs the frozen, lockfile-based install of each target directory;
`linkdex sync` is `install` followed by `apply`. Run **`sync` whenever packages were (re)installed**:
`npm ci`, `uv sync` and friends delete or replace links, and `apply` puts them back (the fresh
install becomes the new backup, so `restore` still returns to the installed state). Repeating `sync`
is safe; nothing is cached or made incremental, every run installs again.

Per directory the manifest/lockfile in the **directory root** decide (nested lockfiles are ignored):

| Lockfile | Command |
|---|---|
| `pnpm-lock.yaml` | `pnpm install --frozen-lockfile` |
| `package-lock.json`, `npm-shrinkwrap.json` | `npm ci` |
| `yarn.lock` | `yarn install --immutable` (Yarn Classic: `--frozen-lockfile`; generation read from the lockfile) |
| `bun.lock`, `bun.lockb` | `bun install --frozen-lockfile` |
| `uv.lock` (+ `pyproject.toml`) | `uv sync --locked` |

Node.js and uv are independent: a failure of one does not stop the other. Rules:

* Several Node.js lockfiles in one root are a conflict; Node.js is skipped.
* `packageManager` / `devEngines.packageManager` must name the tool of the lockfile and be an exact
  version; the installed tool must report that version (and the Yarn generation must match).
  With an integrity hash (`pnpm@10.0.0+sha512…`) the command runs through `corepack` (not supported for Bun).
  Corepack runs with strict mode, project spec on, and no auto-pin or download prompt.
* Environment: `CI=true`, `GIT_TERMINAL_PROMPT=0`; uv gets `UV_PROJECT`, `UV_PROJECT_ENVIRONMENT=<dir>/.venv`,
  `UV_NO_ACTIVE`; npm and pnpm are pinned to the directory (no global install, `lockfile_dir`, `modules_dir`,
  per-project virtual store; both `npm_config_` and `pnpm_config_` prefixes for pnpm 11).
* A missing CLI, an invalid manifest, or `node_modules`/`.venv` that is not a plain directory is a skip, not a failure.
* The installer must not edit manifests or lockfiles; changed inputs are put back and reported
  (`; restored modified package-lock.json`).
* Installer output is never printed: only fixed categories (e.g. `authentication`, `network`) are
  summarized on failure, because output can contain registry credentials.
* `--require-tracked` accepts only Git-tracked regular files (no merge conflict, symlink or submodule) as
  inputs, and uses untracked root lockfiles for conflict detection. Without it every regular file counts.
* `--timeout D` bounds the install phase: the running installer (with all its children, which run in their
  own process group) is killed and reported `timed out`, remaining directories are
  `skipped (setup time budget exhausted)` and `sync` does not apply. SIGINT/SIGTERM stop installers the same way.
* `-n` prints `<command>: would run` and installs nothing.

Exit status is 1 when an install failed or timed out; `sync` still applies the other links then.
`--porcelain` prints one line per result for programs: `install<TAB>/abs/dir<TAB>npm ci: succeeded`.

Go, Rust, Python and Node.js adapters stay as described below; `--skip-lang` removes an adapter
(e.g. `--skip-lang go,rust` where a `go.work` above the repositories or `.cargo/config.toml` inside them is unwanted).

## Workspace members and targets

By default the root is searched. For a workspace of several repositories where only some may be changed:

```
linkdex sync --root /work \
  --member /work/app --member /work/sdk --member /work/vendored   # discovery (what can be linked to)
  --target /work/app --target /work/sdk                           # modification (what may be changed)
```

* `--member DIR` replaces the search below `--root` by a search below each member (depth counted from
  the member). State (`.linkdex/`) and `go.work` stay in `--root`. Directory names do not matter.
* `--target DIR` limits modification: only packages inside a target are linked as consumers, and
  `install` runs in exactly the target directories (their root lockfile; no search). Packages of
  members that are not targets are still found and used as link providers, but are never changed.
* Without `--target`, `install` runs in the members, or, without members, in every discovered package directory;
  all consumers are linked. `status` and `restore` always act on everything recorded in the state.

## Directory layouts

Directory names are arbitrary aliases; identity comes from manifests
(`go.mod` module, `Cargo.toml` `[package].name`, `pyproject.toml` `[project].name`,
`package.json` `name`). Hidden directories, `node_modules`, `vendor`, `target`,
`venv` and `__pycache__` are never searched.

```
# workspace/*                       # repos/*/*
~/dev/workspace/                    ~/dev/repos/
  web-app/    (package.json)          acme/
  ui-kit/     (package.json)            api/    (go.mod)
  tools/      (go.mod)                  sdk/    (go.mod)
                                      personal/
cd ~/dev/workspace && linkdex apply     site/   (pyproject.toml, .venv/)
                                      shared/   (pyproject.toml)
                                    linkdex apply --root ~/dev/repos
```

Each root is an independent workspace: state lives in `<root>/.linkdex/state.json`
(self-ignoring via `.linkdex/.gitignore`) together with backups. Two workspaces can be
linked at the same time, even with identical package names, without influencing each other.

**Nested packages.** Packages inside other packages (e.g. `packages/*` of a JS monorepo
or crates in a Cargo workspace) are discovered like any other as long as they are within
`--depth`; their directory position does not matter. Raise `--depth` if they are deeper;
lower it (or point `--root` at a subtree) to exclude them.

## Matching rules

A declared dependency is matched to a discovered package of the *same language* and
name. A package never matches itself. linkdex does **not** guess:

* **ambiguous** – several local packages share the name: reported, nothing linked.
* **incompatible** – the single candidate's version does not satisfy the declared
  constraint (semver for npm/Cargo, PEP 440 subset for Python; Go versions are not
  compared): reported, nothing linked.
* **skipped** – technically impossible (see adapters), reported with the reason.

`scan` / `apply -n` print packages, links, ambiguities, incompatibilities, skips and
planned actions. `apply` is idempotent; re-running it only repairs drift.

## Adapters

| Language | Mechanism | Where | Restore |
|---|---|---|---|
| Go | `go.work` with `use` entries | `<root>/go.work` | removes our `use … // linkdex` lines; deletes the file if linkdex created it |
| Rust | `[patch.crates-io]` / `[patch."<git url>"]` | `<consumer>/.cargo/config.toml` (marker block) | removes the block; deletes the file if linkdex created it |
| Python | editable install (default) or managed `.pth` (source path) | consumer's `.venv` or `--python` interpreter | uninstalls and reinstalls the previous version; or deletes the `.pth` |
| Node.js | symlink into `node_modules` | `<consumer>/node_modules/<name>` | removes link, moves the original back |

Manifests (`go.mod`, `Cargo.toml`, `pyproject.toml`, `package.json`) and lockfiles are never edited.

### Go
Creates `<root>/go.work` with `use` for every module taking part in a link (and `go`
set to the highest module version). An existing `go.work` is preserved: only missing
`use` lines are appended, tagged `// linkdex`. Needs the modules below the root; a
`go.work` in a parent directory of root is not considered. `go.work.sum` (if Go creates one) is left in place on restore.

### Rust
For each consumer, patches the registry (or git, when the dependency declares `git =`) source
to the local crate path via `.cargo/config.toml`. Dependencies that already use `path`
or an alternate `registry` are ignored. If the config already has the same `[patch…]` table,
linkdex refuses and asks you to merge manually. *Exception to "lockfiles unchanged":*
Cargo itself may rewrite `Cargo.lock` when building with a patch (and `--locked` builds will fail).
Rust is only unit/integration tested on the generated configuration (no cargo in the test environment).

### Python
Requires an existing repository-local `<consumer>/.venv`; otherwise the link is skipped.
Runs `uv pip install --python .venv/bin/python -e <provider>` (falls back to `python -m pip`).
Dependencies of the provider are installed normally; pass extra installer flags via
`LINKDEX_PIP_ARGS` (e.g. `--no-deps`, `--no-build-isolation`). Only `pyproject.toml` projects are
discovered (`[project]`, optional-dependencies, `[dependency-groups]`); `setup.py`/Poetry-only projects are not.
*Synchronization:* editable installs pick up source edits immediately; changes to the provider's
dependencies or entry points need a re-run of `apply` after `uv sync`/`pip install` (which may
replace the editable install by the registry one — `status` reports this as drifted). *Restore*
uninstalls the editable package and reinstalls the version that was previously installed (needs index access;
if it fails the error is shown and the state is kept).

#### Choosing the interpreter and link method
* `--python EXE` (env `LINKDEX_PYTHON`): Python executable (path, or a name on `PATH`) to link into, e.g. a
  Blender-bundled Python. Default: `<consumer>/.venv`. Works for both modes; any interpreter whose
  `sysconfig` purelib directory is writable.
* `--python-mode editable|path` (env `LINKDEX_PYTHON_MODE`): `editable` (default, as above) or `path`.
* Changing mode or interpreter of an existing link requires `linkdex restore` first.

#### Source-path mode (`--python-mode path`)
Writes `<purelib>/linkdex-<name>.pth` (first line `# linkdex managed - do not edit`) containing the
provider's source directory. Nothing is written to the provider and no pip/uv is run, so read-only providers work.
* Layout: `<provider>/src` if it exists (src layout), otherwise the provider directory itself (flat layout;
  only packages with `__init__.py`, plus a single module named like the project, are considered).
* An existing file of that name not written by linkdex is never overwritten or removed. One file per provider
  per interpreter: two consumers sharing an interpreter share the file, and restoring one removes it.
* **Precedence:** a `.pth` path is appended to `sys.path` *after* site-packages. An already installed
  package or distribution of the same name therefore wins. `apply` checks the interpreter first
  (distribution metadata and `find_spec` of each top-level name) and refuses with a `conflict:` error,
  writing nothing; after writing it verifies that the modules resolve into the provider. `status` re-checks
  this and reports `drifted (… shadowed …)` if an installed package now shadows the source path.
  Uninstall the conflicting package (or use editable mode) to resolve.
* **Out of scope:** dependencies are not installed, no distribution metadata is created (so
  `importlib.metadata`, `pip list` and entry points do not see the provider), and C extensions are not built.
  Already installed packages (e.g. NumPy) are left untouched. Pure-Python source only.
* Verified with real interpreters in tests (venvs: src/flat layout, read-only providers, several providers,
  re-run, conflicts, unmanaged files, restore). The method is generic (nothing Blender-specific); for Blender pass
  its bundled Python executable to `--python`.

### Node.js (npm, pnpm, Yarn Classic/Modern with `nodeLinker: node-modules`)
Replaces `node_modules/<name>` (or `node_modules/@scope/<name>`) of the consumer by a symlink to the
provider directory — not a global `npm link`. The original entry (directory, or pnpm's symlink into
`.pnpm`) is moved to `.linkdex/backups` and put back on restore. The package manager is detected
(lockfile / `packageManager`) for display only; resolution works the same in all layouts.
Requirements and caveats:

* The consumer must already have a `node_modules` (run install first); otherwise skipped.
* **Yarn Plug'n'Play** (`.pnp.cjs`, `nodeLinker: pnp`) is unsupported and skipped.
* **Reinstall**: `npm ci`/`pnpm install`/`yarn install` can delete or overwrite the link. `linkdex status`
  shows `drifted`; re-run `apply` (the fresh install becomes the new backup).
* **Build output**: the provider is used as-is, so its `main`/`exports` (e.g. `dist/`) must be built by you; linkdex does no builds or watching.
* **Peer dependencies**: Node resolves the provider's own imports from the provider's real path, so
  a peer (e.g. `react`) is looked up in the *provider's* `node_modules`, not the consumer's. This can produce
  duplicate copies; install the peer in the provider or use bundler dedupe/`resolve.alias`.
* Transitive consumers (a registry package that itself depends on the provider) are not rewired — only direct dependencies.

## Not covered / tradeoffs

* No watch/build orchestration.
* Yarn PnP, Poetry/setup.py-only Python projects, alternate Cargo registries, Go `replace`-style linking are unsupported.
* Version checks are best effort; unparsable constraints (tags, URLs, `workspace:`) count as compatible.
* Apply is not transactional: if one action fails the others still run; failures are reported with exit status 1 and recorded actions can be restored.

## Tests

`go test ./...` runs fixtures in `internal/integration`: simultaneous independent workspaces,
apply/status/restore, duplicate names, incompatible versions, npm/pnpm/Yarn-classic/Yarn-modern/PnP
layouts (synthetic `node_modules`, resolved with real `node` when installed), Go (including a real `go build`),
Rust (config generation) and Python (real `uv` venv; skipped if `uv` or the network is unavailable).
`internal/install` tests every installer (fake CLIs, Corepack, environment, timeout/cancellation with background
children, input restoration, Git-tracked inputs). `sync_test.go` covers members/targets, repeated `sync`
after a reinstall, the time budget and **real** `npm ci`, `pnpm install --frozen-lockfile` and `uv sync --locked`
runs linking a local provider twice (skipped when the tool or the registry is unavailable; set `LINKDEX_NO_NETWORK=1`
to skip them). Not tested: Yarn and Bun against real CLIs, Corepack with a real download, Windows
(`install` uses process groups on Unix; elsewhere only the direct process is stopped).
