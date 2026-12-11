# linkdex

A standalone Go CLI that connects the development dependencies of several local
repositories/packages — without publishing them and without a monorepo. It has no
dependency on any other tooling.

```
linkdex scan    [--root DIR] [--depth N]            # discover packages, matches, plan
linkdex apply   [--root DIR] [--depth N] [-n]       # create the links (repeatable)
linkdex status  [--root DIR] [--depth N]            # linked / drifted / pending
linkdex restore [--root DIR] [--depth N] [-n]       # undo everything recorded
```

`--root` defaults to the current directory, `--depth` (default 3) is how many
directory levels below the root are searched, `-n/--dry-run` shows the plan and changes nothing.

Build: `go build -o linkdex ./cmd/linkdex` · Test: `go test ./...`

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
| Python | editable install | consumer's `.venv` | uninstalls; reinstalls the previously installed version |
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
