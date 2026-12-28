# Security Policy

## What k8s-rigging can do

k8s-rigging is a library and an engine plugin. It runs **as the program that embeds it**, or as
the plugin a host launches, with that program's cluster credentials and registry access. It reads
only the kubeconfig its session hands it, never a file, environment variable or default location
of its own. The plugin runs with the host's environment: it builds with the host's docker and its
credentials. What it does with them:

- **It creates objects in the cluster and namespace it is given, and removes only its own.**
  Everything it creates carries its identity's labels (`rigging.io/*` by default), and removal
  goes by those labels. It never changes the current kube context, and never overwrites a
  kubeconfig entry it did not add.
- **It builds and pushes images only where the stack says**, to the registry it is given or the
  one the cluster publishes. Registry credentials come from a keychain the embedding program
  supplies; the library stores none.
- **It forwards ports to `127.0.0.1` only** (the in-cluster registry's port-forward).

## Supported versions

k8s-rigging is pre-stable (`v0.x`). Only the latest release receives fixes.

## Verifying a release

Releases are signed with [cosign](https://github.com/sigstore/cosign) keyless signing: the signature is tied to the
GitHub Actions workflow that built the release, not to a key someone could leak. `.github/workflows/release.yml`
runs the shared workflow in [blairham/.github](https://github.com/blairham/.github)
(`.github/workflows/go-release.yml`), so the signing identity is that shared workflow; the certificate also names this
repository. A release is built by a workflow running on `main` (release-please merges and tags, then calls it), so
the certificate names `main` as its ref and the release's commit as its SHA: pin the SHA, which ties the signature to
exactly that tag.

`checksums.txt` is signed; it lists the digest of the source archive (releases before the CLI was
retired also carried binaries). Verify the signature, then the archive against it:

```sh
VERSION=v0.0.0
SHA=$(gh api "repos/blairham/k8s-rigging/commits/$VERSION" --jq .sha)
cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/blairham/\.github/\.github/workflows/go-release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository blairham/k8s-rigging \
  --certificate-github-workflow-sha "$SHA" \
  --bundle checksums.txt.sigstore.json checksums.txt
sha256sum --check --ignore-missing checksums.txt
```

Go modules are also pinned by the [Go checksum database](https://sum.golang.org): `go get` refuses a tag whose
content changed.

## Reporting a vulnerability

Report it privately through
[Security → Report a vulnerability](https://github.com/blairham/k8s-rigging/security/advisories/new),
not in a public issue.
