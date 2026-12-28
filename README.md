# k8s-rigging

[![CI](https://github.com/blairham/k8s-rigging/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/k8s-rigging/actions/workflows/ci.yml)
[![CodeQL](https://github.com/blairham/k8s-rigging/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/k8s-rigging/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/blairham/k8s-rigging/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/k8s-rigging)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/k8s-rigging.svg)](https://pkg.go.dev/github.com/blairham/k8s-rigging)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/k8s-rigging)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**k8s-rigging** runs a multi-service development environment on Kubernetes from one declarative
stack file. It is a CLI and a Go library: the CLI is built only on the public packages, so a tool
that embeds the library can do anything the CLI does.

> [!NOTE]
> **Pre-release.** It can load a stack, bring it up on a cluster you already have, read it back
> and tear it down, from the command line or as a library, building its images. Local port
> forwards and clusters of its own are not here yet; see [Known gaps](#known-gaps).

## Why

A development environment is usually described twice: once for a laptop and again for the
cluster, and the two drift. k8s-rigging reads [stack-spec](https://github.com/blairham/stack-spec)'s
neutral `stack.yaml`, the same model other engines run, and adds only a typed `kubernetes:` block
for what a Kubernetes-native engine alone can honor. The cluster comes from `backends.yaml` or a
flag, never from the stack file, so one stack runs wherever the backend points.

On a shared cluster it has to be safe to run beside everything else, so it **never touches what it
did not create**: everything it makes carries its identity's labels, removal goes by those labels,
and it never changes your current kube context.

## What works

| | |
|---|---|
| Stacks | stack-spec's model plus the `kubernetes:` block, strictly decoded: every problem reported at once, by file, line and column; a block for another engine refused, never ignored |
| Workloads | Deployments, StatefulSets with storage, Jobs, readiness, resources, `dependsOn` ordering; the model's files, init steps, sidecars, `fsGroup` and shell-string commands |
| Secrets | generated values, a CA per environment and the TLS certificates it signs, values from the caller, references to Secrets made elsewhere; values never printed, only fingerprints |
| Apply | server-side apply as one KEP-3659 ApplySet per scope, level by level with readiness, pruning what dropped out of the stack |
| Read back | `list`, `status` and `describe` from the cluster's labels alone, with no stack file needed |
| Library | `Engine` implements stack-spec's engine contract and passes its conformance suite |
| Plugin | the engine as a signed plugin, `ghcr.io/blairham/stack/engine/k8s-rigging` (stack-spec's engine plugin protocol, family `stack-engine`), so a host such as kind-compose runs it for `engine: k8s-rigging` without compiling it in; see [The engine plugin](#the-engine-plugin) |

## Quick start

```sh
go install github.com/blairham/k8s-rigging/cmd/k8s-rigging@latest
```

Or download a signed archive from the [releases](https://github.com/blairham/k8s-rigging/releases). It is not
in Homebrew; if you installed it from `blairham/tap`, `brew uninstall k8s-rigging` and use one of these.

A `stack.yaml` is stack-spec's model plus a `kubernetes:` block:

```yaml
kubernetes:
  isolation: shared            # or dedicated: a control plane of its own
  secrets:
    db-password:
      generate: {length: 32}
    web-tls:
      tls: {hosts: [web.example.dev]}
services:
  db:
    image: postgres:17
    ports: [5432]
    volumes: [{type: volume, source: data, target: /var/lib/postgresql/data}]
    secrets:
      POSTGRES_PASSWORD: {ref: db-password}
    kubernetes:
      kind: StatefulSet
      storage: {size: 5Gi}
  web:
    image: example.dev/web:1
    ports: [{container: 8080, name: http}]
    kubernetes:
      expose: [{port: http, host: web.example.dev}]
```

Beside it, name the cluster in `backends.yaml`:

```yaml
backends:
  dev:
    cluster:
      provider: existing
      options: {context: dev}   # a context of your kubeconfig; the current one by default
default: dev
```

Then:

```sh
k8s-rigging validate    # check the stack, without a cluster
k8s-rigging plan        # every object and Secret up would make; changes nothing
k8s-rigging up          # apply, and wait for every service to be ready
k8s-rigging status      # each service's state
k8s-rigging down        # remove the environment
```

[Getting started](docs/getting-started.md) walks through it on a local kind cluster.

## How it runs

The CLI loads the stack, resolves the backend (`backends.yaml` in the project, then in your config
directory, then flags), and hands the library a kubeconfig holding the one context it was given.
The library then:

1. **resolves** the stack for one environment on one cluster (`stack`), with no I/O;
2. **plans** every Secret (`secret`) and **renders** every object into units with readiness rules
   (`render`), again with no I/O;
3. **applies** the plan as ApplySets, waiting for each level to be ready and pruning what was
   dropped (`apply`);
4. **reads back** what is running by its labels alone (`inspect`).

The `existing` provider, from [cluster-providers](https://github.com/blairham/cluster-providers),
is the only one so far: it runs on a cluster you already have and never changes its current
context. Every package and what it may import is in [Packages](docs/architecture/packages.md).

### The engine plugin

`plugins/k8s-rigging` is the engine as a plugin binary, its own Go module, released as
`plugins/k8s-rigging/vX.Y.Z` and published signed to `ghcr.io/blairham/stack/engine/k8s-rigging`.
A host downloads it, verifies its signature and launches it; the session crosses as a kubeconfig.
A backend may set these options for it:

```yaml
engine: k8s-rigging
engineOptions:
  identity: {name: devtool, domain: devtool.example.dev, partOf: devtool} # default rigging, rigging.io
  adopt: false   # take over same-named objects it did not create
  poll: 1s       # how often readiness is checked
  projectDir: .  # build contexts are relative to this; default the host's directory
  docker: docker # the docker that builds images
  platform: ""   # e.g. linux/amd64; default docker's
  registry: {push: localhost:5001, pull: registry:5000} # default the cluster's own
  inClusterRegistry: false # run a registry in the cluster when it has none
```

The plugin runs with the host's environment, so a secret taken from the caller is read from it,
and builds use docker's own credentials and settings.

### Image builds

A service with `build:` is built with `docker buildx` and pushed to a registry the cluster pulls
from, tagged by its content (`h-` and a hash of the build's settings and context), so an image the
registry already has is not built again. The registry is, in order: the engine's `registry`
option; the cluster's own, from its provider or published in `kube-public/local-registry-hosting`
(KEP-1755, as kind's local registry is); or, with `inClusterRegistry`, a registry the engine runs
in the cluster (`rigging-registry` namespace), pushed to through a port-forward and pulled by
nodes from `localhost:<node port>`. With none, `up` refuses the stack and says so. Any OCI
registry works, with standard docker credentials; there is no code for any one provider.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | a stack up on a local cluster, read back, and torn down |
| [Stack file reference](docs/reference/stack-file.md) | the `kubernetes:` blocks, tokens, extensions and the identity |
| [CLI reference](docs/cli.md) | every command and option, generated from the commands' help |
| [Packages](docs/architecture/packages.md) | what each package does, and the rules the tests enforce |
| [Docs index](docs/README.md) | everything above, by kind |

### Known gaps

- No local port forwards: `up` prints the services' addresses inside the cluster.
- No clusters of its own: `existing` is the only provider, `-vcluster` is refused by this build,
  and `isolation: dedicated` is refused on a cluster that is not layered.

## Tests

```sh
go test -race ./...
```

No docker or cluster needed, and no test reads your real kubeconfig or home directory. The
**envtest tier** (`apply`, the root package's engine and conformance tests, and the CLI's lifecycle
test) runs a real kube-apiserver and etcd; it skips without their binaries, and `make test-envtest`
fetches them and fails without them, as CI does. `architecture_test.go` enforces the import graph and
that only the CLI touches the process.

## Contributing

Contributions are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md), and this project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately, never in a public issue: see [SECURITY.md](SECURITY.md), which
also says what k8s-rigging does with the credentials it is given. Releases are signed with cosign;
see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
