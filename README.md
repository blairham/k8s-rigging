# k8s-rigging

A CLI and a Go library for running a multi-service development environment on Kubernetes from
one declarative stack file.

> **Status: pre-release.** It can load a stack, bring it up on a cluster you already have, read
> it back and tear it down, from the command line or as a library. Image builds, local port
> forwards and clusters of its own are not here yet.

## The stack file

A stack is [stack-spec](https://github.com/blairham/stack-spec)'s neutral model, `stack.yaml`
(plus an optional `stack.local.yaml`), with a typed `kubernetes:` block for what only a
Kubernetes-native engine can honor:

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

A block for another engine (such as `compose:`) is refused, never ignored. Every problem in a
stack is reported at once, located by file, line and column.

Environment values and exposed hosts may use three tokens: `${rigging:environment}`,
`${rigging:owner}` and `${rigging:namespace}`. Any other `${rigging:...}` is an error; every other
`${...}` is passed to the service untouched. Tokens never read your environment.

An extension registered by the embedding tool is configured under `kubernetes.extensions.<name>`, and its settings are decoded strictly into its own type: an unknown key or an unregistered extension is a located problem.

```go
s, err := stack.Load(ctx, stack.LoadOptions{Root: os.DirFS(dir)})
```

## The command line

```sh
go install github.com/blairham/k8s-rigging/cmd/k8s-rigging@latest
```

Or download a signed archive from the [releases](https://github.com/blairham/k8s-rigging/releases). It is not
in Homebrew; if you installed it from `blairham/tap`, `brew uninstall k8s-rigging` and use one of these.

The cluster and engine come from `backends.yaml`, never from the stack file. Beside the stack:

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
k8s-rigging list        # every environment on the cluster
k8s-rigging describe    # the backend that runs it, and what each service is made of
k8s-rigging down        # remove the environment
```

`-cluster existing -context dev` chooses the same without a file. The `existing` provider is the
only one so far: it runs on a cluster you already have, reads the kubeconfig you name (the first
file in `$KUBECONFIG`, else `~/.kube/config`), and never changes its current context. Every
command and option is in [docs/cli.md](docs/cli.md).

## Packages

| Package | What it does |
|---|---|
| `identity` | who the library acts as, and the versioned naming contract every label, namespace and context follows |
| `capability` | typed facts about a cluster: registry, load balancers, ingress, node groups, workload identity, layering |
| `stack` | loads and validates a stack: the model, then its `kubernetes:` blocks, and resolves it for one environment |
| `portstore` | which host ports each environment on this machine uses, kept in one locked, atomically written file |
| `secret` | plans every Secret an environment needs: generated values, a CA and the TLS certificates it signs, values from the caller, and checks for Secrets made elsewhere. Values are never printed, only fingerprints |
| `render` | turns a resolved stack and its secret plan into a `Plan`: every object, grouped into units with readiness rules, for the environment and for the host under a layered cluster. Extensions contribute objects of their own |
| `apply` | applies a plan with server-side apply as one ApplySet per scope, waits for each level to be ready, prunes what dropped out, and tears an environment down from its labels. It never touches an object it did not create unless told to adopt it |
| `cluster` | turns a stack-spec engine session into clients, and reads the cluster's capabilities and stable ID. `FromProvider` adapts a session from [cluster-providers](https://github.com/blairham/cluster-providers), whose `existing` provider the CLI uses |
| `inspect` | reads environments back from a cluster by their labels alone: which exist, their health, and what each service is made of |
| `rigging` (the root) | `Engine`, which implements stack-spec's engine contract (check, up, down, status, describe, endpoints, scale, restart, kill, logs, exec) and passes its conformance suite, plus `Plan` and `List` |
| `command` | the CLI, on the packages above alone: `validate`, `plan`, `up`, `down`, `list`, `status`, `describe` |

The library never touches the process: no environment reads, standard streams, exits or home
directory. Callers pass everything in.

## Identity

Everything the library creates is marked as its own, so it never touches what it did not create.
The defaults:

| | Default |
|---|---|
| API group and label/annotation prefix | `rigging.io` |
| server-side apply field manager | `rigging` |
| namespace prefix | `rigging-` |
| kube context prefix | `rigging/` |

A tool that embeds the library passes its own `identity.Identity` instead.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Security issues go through [SECURITY.md](SECURITY.md).

## License

[Apache 2.0](LICENSE).
