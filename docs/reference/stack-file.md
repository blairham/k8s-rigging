# Stack file reference

A stack is [stack-spec](https://github.com/blairham/stack-spec)'s neutral model, `stack.yaml`
(plus an optional `stack.local.yaml`, merged after it), with a typed `kubernetes:` block for what
only a Kubernetes-native engine can honor. The service model itself (images, ports, volumes,
secrets, readiness, `dependsOn`) is stack-spec's; this page covers what k8s-rigging adds.

## The `kubernetes:` blocks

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

The top-level block holds the environment's isolation and its Secrets: generated values, TLS
certificates signed by the environment's own CA, values the caller supplies, and references to
Secrets made elsewhere. A service's block chooses its workload kind and storage, how it is exposed,
and the pod details the neutral model has no words for (node group, labels, annotations, pod
fields). The renderer's test stacks, [`plain`](../../render/testdata/plain/stack.yaml) and
[`layered`](../../render/testdata/layered/stack.yaml), are worked examples of most of them.

## Files, init steps, sidecars and `fsGroup`

These are stack-spec's model fields (`services.<name>.files`, `init`, `sidecars` and `fsGroup`), so
a stack that uses them runs on either engine. On Kubernetes, files are one ConfigMap per pod, init
steps are init containers, sidecars are containers of the service's pod (sharing its network and
lifecycle), and `fsGroup` is the pod's `securityContext.fsGroup`. A Job cannot have sidecars.

One detail stays in the service's `kubernetes:` block: `sharedStorage` lists the sidecars that
mount the service's persistent volumes as well.

```yaml
services:
  web:
    image: example.dev/web:1
    fsGroup: 2000
    files: [{path: /etc/web.conf, content: "listen :8080\n"}]
    sidecars: [{name: proxy, image: example.dev/proxy:1, ports: [{name: proxy, container: 8443}]}]
    kubernetes:
      sharedStorage: [proxy]
```

**Deprecated:** the same four fields inside the `kubernetes:` block still work for one release,
with a warning (a check event at `Up`) naming where each moves; they will be removed in the next.
Setting one in both places is an error. A sidecar written in the block keeps its
`inheritEnvironment` and `sharedStorage` keys until then.

A block for another engine (such as `compose:`) is refused, never ignored. Decoding is strict: an
unknown key is an error, and every problem in a stack is reported at once, located by file, line
and column.

## Tokens

Environment values and exposed hosts may use three tokens: `${rigging:environment}`,
`${rigging:owner}` and `${rigging:namespace}`. Any other `${rigging:...}` is an error; every other
`${...}` is passed to the service untouched. Tokens never read your environment.

## Extensions

An extension registered by the embedding tool is configured under
`kubernetes.extensions.<name>`, and its settings are decoded strictly into its own type: an unknown
key or an unregistered extension is a located problem.

```go
s, err := stack.Load(ctx, stack.LoadOptions{Root: os.DirFS(dir)})
```

## Identity

Everything the library creates is marked as its own, so it never touches what it did not create.
The defaults:

| | Default |
|---|---|
| API group and label/annotation prefix | `rigging.io` |
| server-side apply field manager | `rigging` |
| namespace prefix | `rigging-` |
| kube context prefix | `rigging/` |

A tool that embeds the library passes its own `identity.Identity` instead. The names derived from
an identity are a versioned contract, pinned by `identity/testdata/contract-v1.golden`.

## The backend is not in the stack

The cluster and engine come from the host that runs the engine (such as kind-compose's
`backends.yaml`, with `engine: k8s-rigging`), never from the stack file. The engine's own options
are in the [README](../../README.md#the-engine-plugin).
