# AGENTS.md: k8s-rigging

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

A Go library for running a multi-service development environment on Kubernetes from one
declarative stack file: stack schema and validation, rendering to Kubernetes objects, image
builds, server-side apply, a cluster or vcluster per environment, scaling, local port forwards,
named side-by-side copies ("rigs") and reusable stack fragments. Module
`github.com/blairham/k8s-rigging`, package `rigging`, Go 1.27.

**Pre-release.** The repository is set up; the code has not landed yet. Until it does, `doc.go`
is the whole module.

## Quick reference

| | |
| --- | --- |
| `make build` | `go build ./...` |
| `make test` | `go test -race ./...` (no cluster, no docker) |
| `make fmt` / `make vet` / `make tidy` | gofumpt, `go vet`, `go mod tidy` |

## Design decisions

- **Identity is an option, with neutral defaults.** API group and label/annotation prefix
  `rigging.io`, field manager `rigging`, kube context prefix `rigging/`, stack file
  `rigging.yaml`. A tool that embeds the library passes its own identity; the library never
  hard-codes another tool's names.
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
  pull request tags and calls `release.yml`, which runs `go-release.yml`. It is a library, so
  nothing is built: the release is the tagged source archive, a signed `checksums.txt` and
  provenance. The first release is `v0.0.0`. No image, no Homebrew formula until there is a CLI.
- The repository needs the same settings as the other release-please repos: the
  `RELEASE_APP_CLIENT_ID` variable, the `RELEASE_APP_PRIVATE_KEY` secret, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- `go test -race ./...` needs no cluster and no docker: fake the cluster with client-go's fake
  clientset, and point `KUBECONFIG`, `HOME` and `XDG_STATE_HOME` at `t.TempDir()`. Tests never
  touch the real kubeconfig or a real cluster.
- New functionality comes with tests in the same pull request; a bug fix with the test that would
  have caught it.
