# AGENTS.md: k8s-rigging

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

A CLI and a Go library for running a multi-service development environment on Kubernetes from
one declarative stack file: stack loading and validation, rendering to Kubernetes objects, image
builds, server-side apply, a cluster or vcluster per environment, scaling, local port forwards,
named side-by-side copies ("rigs") and reusable stack fragments. Module
`github.com/blairham/k8s-rigging`, package `rigging`, Go 1.27.

**Both a CLI and a library.** The engine packages are public and semver-governed; the CLI
(`command/`, Nomad layout on hashicorp/cli and jessevdk/go-flags) is built only on them, so an
embedding tool can do anything the CLI does.

**Pre-release.** What exists so far:

| Package | What it does |
| --- | --- |
| `identity` | the `Identity` value (`Default()` is a function) and the versioned naming contract, pinned by `identity/testdata/contract-v1.golden` |
| `capability` | `Capabilities`: typed facts about a cluster, never guessed from a context name |
| `stack` | loads `stack.yaml` with stack-spec, then decodes and validates the `kubernetes:` blocks; `Resolve` (pure) turns a stack into a `Spec` for one environment on one cluster |
| `portstore` | the per-machine record of host ports per environment: locked, atomic, never read as empty when corrupt |
| `secret` | `Plan` decides every Secret for an environment (generated, TLS from its own CA, caller-supplied, external) with an injected clock and randomness; a `Set` never prints values |
| `render` | `Render` (pure) turns a `stack.Spec` and a `secret.Set` into a `Plan` of units in two scopes, workload and host; `Extension` adds objects |
| `apply` | makes a `render.Plan` real: one KEP-3659 ApplySet per scope (widen, server-side apply level by level with readiness, prune, narrow), refusing objects it did not create unless adopting; `Down` tears an environment down from the cluster alone |
| `cluster` | clients for a stack-spec engine session, and the cluster's capabilities (from the session, else discovered) and stable ID (the `kube-system` UID); `FromProvider` adapts a `github.com/blairham/cluster-providers` session, the CLI's only way to a cluster |
| `image` | `Builder.Ensure` builds services with docker buildx to a file and pushes them from the process (go-containerregistry, injected keychain), tagged by `ContentTag`, skipping what the registry has; `InCluster` runs a registry Deployment for a cluster with none. Registry-neutral: no provider-specific code |
| `inspect` | reads environments back by their labels alone: `List`, `Describe`, a health per environment and a state per service |
| `rigging` (root) | `Engine`, stack-spec's engine contract on top of all of the above, run against stack-spec's conformance suite; `Plan` and `List` besides |
| `plugins/k8s-rigging` | its own module: the engine as a plugin binary (stack-spec's `plugin/serve`), with options `identity`, `adopt` and `poll`, and secrets from its process; released as `plugins/k8s-rigging/vX.Y.Z` and published to `stack/engine/k8s-rigging` by `publish-plugin.yml`, and built to a local layout by the `Plugin artifacts` CI job on every change. Its `go.mod` replaces the library with `../..`; `make` targets run in both modules, and its envtest conformance runs over the plugin protocol |
| `command`, `cmd/k8s-rigging` | the CLI: `validate`, `plan`, `up`, `down`, `list`, `status`, `describe`, `version`; the backend comes from `backends.yaml` and flags through stack-spec's `backends` package |

## Package rules

`architecture_test.go` enforces these, and `TestArchitectureCanFail` shows each check firing on
`testdata/arch/`:

- **The import graph.** Every package is listed in `importGraph` with the in-module packages it
  may import. A new package fails the test until it is added there.
- `identity`, `capability` and `portstore` import only the standard library. `secret`
  and `render` add `k8s.io/api` and `k8s.io/apimachinery`, never a client; `apply`, `cluster`,
  `inspect` and the root talk to a cluster, only through clients built from an engine session.
- **Only `command/`, `cmd/` and `plugins/` touch the process**: no `flag`, `log` or `os/signal`, and none of
  `os`'s environment, stream, exit, working-directory or home-directory members elsewhere.
- **No package-level `var`.** Defaults are functions and sentinel errors are constants. The one
  exception is a main package under `cmd/`, for the version the release build stamps with
  `-ldflags -X`.

A change to any name the naming contract derives (labels, annotations, namespaces, contexts,
ApplySet parents, hashes) breaks running environments: bump `identity.ContractVersion` and
regenerate the golden with `go test ./identity -run TestNamingContract -update`, on purpose only.

## Quick reference

| | |
| --- | --- |
| `make build` | `go build ./...` |
| `make test` | `go test -race ./...` (no cluster, no docker; the envtest tier skips without its binaries) |
| `make test-envtest` | the same, fetching the envtest binaries and failing without them, as CI does |
| `make docs` | regenerate `docs/cli.md` from the commands' help |
| `make fmt` / `make vet` / `make tidy` | gofumpt, `go vet`, `go mod tidy` |

## Design decisions

- **Identity is an option, with neutral defaults.** API group and label/annotation prefix
  `rigging.io`, field manager `rigging`, kube context prefix `rigging/`. A tool that embeds the
  library passes its own identity; the library never hard-codes another tool's names.
- **The stack file is stack-spec's model**, `stack.yaml`, plus a typed `kubernetes:` block. The
  cluster and engine come from `backends.yaml` or a flag, never from the stack file.
- **The library never touches the process**: no env reads, standard streams, `os.Exit`, signals
  or `$HOME` outside `command/` and `cmd/`. Context is the only way to cancel.
- **Never touch what it did not create.** Everything it creates carries its identity's labels,
  and removal goes by those labels. It never changes the current kube context.
- **Registry auth is injected** (a keychain), so the library carries no cloud credential code in
  its core. A cloud-specific keychain, if any, is an optional subpackage on that cloud's plain SDK.
- **Short names inside the cluster, the long name outside.** The repository, module and any CLI
  are `k8s-rigging`; what lands in a cluster says `rigging`. Never `rig` as a binary or alias:
  Homebrew core owns it.

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every
  `.go` file. American English, no em dashes in prose.
- No names of other tools, organizations or their services in code, comments, tests or history:
  examples use neutral names (`example.dev`, `web`, `api`).
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=k8s-rigging`; never
  hand-edit them. It is listed in `repos.yml` there, so the weekly drift check covers it.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test, Fuzz); its checks
  report as `CI / <job>`.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z`
  pull request tags and calls `release.yml`, which runs `go-release.yml`. GoReleaser builds the CLI
  for linux and darwin as release archives, with a signed `checksums.txt` and provenance. There is
  no Homebrew formula: only the ecosystem's user-facing CLIs ship in `blairham/homebrew-tap`. The first release is `v0.0.0`.
- The repository needs the same settings as the other release-please repos: the
  `RELEASE_APP_CLIENT_ID` variable, the `RELEASE_APP_PRIVATE_KEY` secret, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- `go test -race ./...` needs no cluster and no docker. Point `KUBECONFIG`, `HOME` and
  `XDG_STATE_HOME` at `t.TempDir()`. Tests never touch the real kubeconfig or a real cluster.
- **The envtest tier** (`apply`, the root package's engine and conformance tests, and `command`'s
  lifecycle test) runs a real kube-apiserver and etcd through `internal/kubetest`, from the binaries
  `KUBEBUILDER_ASSETS` names; without them it skips, and with `RIGGING_REQUIRE_ENVTEST` set it fails
  instead. There is no controller manager: a test that needs
  a rollout, a finished Job or a removed namespace uses `kubetest.Controller`, driven by watch events.
  With no kubelet there are no pods, so the conformance suite's kill and logs act on none and exec is
  left out.
- **The CLI's help and docs are checked.** `TestHelpListsEveryOption` fails when an option is not in
  its command's help as a whole token, and `TestCLIReferenceIsCurrent` when `docs/cli.md` is stale
  (`make docs`); `TestHelpCheckCanFail` and `TestReferenceCheckCanFail` show each check firing.
  `TestLifecycle` drives every cluster command through the command line on the envtest tier.
- New functionality comes with tests in the same pull request; a bug fix with the test that would
  have caught it.
