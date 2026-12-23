# k8s-rigging architecture (draft 2, for review)

Draft 2 folds in an independent adversarial review of draft 1. Its blocking findings (B1–B6) and
significant ones (S1–S10) are marked where they changed the design.

In this document, "an embedding tool" means any program that imports the library.

## 1. Goals and non-goals

**Goals**
- One declarative stack file runs a multi-service development environment on Kubernetes, with
  Kubernetes-native semantics: Deployments, StatefulSets, Jobs, Services, Ingress, one namespace
  per environment, optional vcluster isolation.
- **Both a CLI and a library.** The library is a product, with a small, documented, semver-governed
  public API. The CLI is built only on public packages: anything the CLI can do, an embedding tool
  can do, including keeping the kubeconfig, the port record and the fragment lock (S6).
- Separately usable parts. Each public package below states what it imports; a tool can take one
  without the rest.
- Local clusters that behave like production, EKS included, through cluster providers.

**Non-goals**
- Replacing Helm, Kustomize or GitOps controllers.
- Running docker-compose files; kind-compose covers that.
- Compatibility with an earlier stack format. The schema starts at `v1alpha1`; an embedding tool
  converts its own format (§9).

## 2. Rules every package follows

1. **No package-level mutable state.** That includes exported default values: defaults are
   functions (`identity.Default()`), never `var`s.
2. **The library does not touch the process.**
   - No env reads, standard streams, `os.Exit`, `signal.Notify`, working directory or `$HOME`.
   - A child process gets an explicit `Cmd.Env`, never the inherited environment.
   - Third-party code that reads the environment (kind, client-go's default loading rules) is
     called with explicit options.
   - Only `command/` and `cmd/` touch the process.
3. **`context.Context` is the only way to cancel.**
4. **Phases are functions from one type to the next; nothing is mutated in place.**
5. **Every I/O seam is an interface**: Kubernetes clients, registries, builders, secret sources,
   cluster providers, clock and randomness.
6. **Typed errors and typed progress events.** Neither carries CLI advice.
7. **Determinism.** Given the same inputs, including a secret plan (§4.5), the same plan comes out
   byte for byte. Nondeterminism (minting keys, picking ports) happens in its own phase with
   injected randomness and clock, before render.
8. **Never touch what it did not create.**
   - Ownership is labels plus an ApplySet (§4.7).
   - An object that exists without our labels is refused unless the caller opts in to adopting it.
   - The current kube context is never changed.
9. **No panics on input.**
10. **Reading never creates** (B2). `plan`, `status`, `list`, `describe` and `down` never create a
    cluster, a namespace or a secret.

## 3. Packages and the import graph (B5)

Leaves first. A package imports only packages above it in this list. A test enforces the graph.

| Package | Imports (in-module) | Purpose |
|---|---|---|
| `identity` | none | `Identity` value, naming contract (§5) |
| `capability` | none | `Capabilities`: what a cluster offers |
| `stack` | identity | the language: types, load, merge, validate, resolve; defines `Composer` and the extension-settings hook |
| `fragment` | stack, *stack-fragments* | thin adapter: implements `stack.Composer` with stack-fragments, mapping its neutral service model to `stack` types and refusing what a stack cannot honor (§12) |
| `secret` | stack, identity | secret plan phase (§4.5); sources env/generate/TLS |
| `secret/sops` | secret | optional source |
| `image` | stack | content hash, `Ref`, `Builder`, `Delivery`, `TagResolver` |
| `image/ecr` | image | optional keychain + tag resolver on the AWS SDK |
| `render` | stack, identity, capability, secret, image (`Ref` only) | Spec + inputs → Plan; `Extension` |
| `apply` | render, identity | ApplySet apply, prune, readiness, teardown, sleep/wake |
| `cluster` | capability, identity | `Provider`, `Session`, `Lookup` |
| `cluster/existing` | cluster | built in; kind, vcluster and plugin providers come from cluster-providers (§13) |
| `inspect` | identity, capability | list, classify, describe from cluster labels alone |
| `kubeconfigstore` | none | context upsert/remove under a lock, atomic |
| `portstore` | none | per-machine port record |
| `forward` | none | port-forwarding |
| `rigging` | all of the above | the orchestrator, `Engine` |
| `command`, `cmd/k8s-rigging` | rigging + helpers | the CLI |

`render` can be used alone: it takes `image.Ref` values and `capability.Capabilities`, and needs
neither the builder nor a cluster.

## 4. The pipeline

```
Load ─► Stack ─► Resolve ─► Spec ─► secret.Plan ─► SecretPlan ─┐
            (stack)        (stack)     (secret: reads cluster, ├─► render.Render ─► Plan ─► apply.Apply
                                        clock, rand)            │    (pure)
                      cluster.Lookup ─► Capabilities ───────────┤
                      portstore ─► PortAssignment ─► (Resolve)  │
                      image.Hash ─► Refs ───────────────────────┘
```

### 4.1 `stack.Load` and `Validate`
- Strict decoding through one path. Errors carry file:line.
- Compose-style merge: `extends:` with cycle detection, keep-first dedupe, and keyed list merges with
  `remove:`, all in one table-driven engine.
- `LoadOptions.Root` is an `fs.FS` rooted at the project. Paths are relative to it, and `extends:`
  cannot leave it.
- `Validate` returns all errors, located, in file order. It covers everything the API server would
  reject later, and typed quantities.
- `extensions:` blocks are decoded strictly by the decoder each registered extension supplies
  (`stack.ExtensionDecoder`). An unknown extension is an error (S2).

### 4.2 `stack.Resolve` → `Spec` (pure)
- Inputs: name, owner, `Identity`, `Capabilities`, a `PortAssignment` (S3).
- Output: concrete names, namespaces, expanded tokens, host ports, expose hosts, and the
  **isolation decision read from the stack** (S1).
- Host ports are allocated before this, by the orchestrator, against a `portstore.Store`. Resolve
  only reads the assignment, so it stays pure.

### 4.3 Images (S4)
- `image.Hash` computes the content-hash tag without building, so `Plan` never builds or pushes.
- The plan records which images it needs. `Engine.Up` builds and delivers any that are missing
  before applying, and a moving tag is never deployed.

### 4.4 `cluster`: providers, sessions and scopes (B1, B2, S9)

```go
type Provider interface {
    Lookup(ctx context.Context, ref Ref) (*Info, error)      // read-only; ErrNotFound
    Ensure(ctx context.Context, req Request) (*Info, error)  // create or adopt; idempotent
    Delete(ctx context.Context, ref Ref) error               // only what it owns
    Open(ctx context.Context, info *Info) (Session, error)   // clients; may own a port-forward
}
type Session interface {
    Clients() Clients            // kubernetes.Interface, dynamic, discovery, REST config
    Host() (Session, bool)       // the host cluster, when this one is layered (vcluster)
    Names() NameMap              // workload object → host object names (vcluster pod twins)
    Close() error
}
```

- `Info` carries `capability.Capabilities`, whether the provider owns the cluster, the kubeconfig,
  and a **cluster ID** stamped into every `Plan`. `Up` refuses a plan made for another cluster (S10).
- `Capabilities` is a set of typed feature flags and settings, not a `Kind` string:
  - load-balancer mode, ingress class, registry, node groups;
  - workload identity, with its fail mode and how associations are requested;
  - whether it is layered.
- Built in: `cluster/existing` and `cluster/kind`. kind's ingress, registry and metrics add-ons are
  declared on the provider.
- `cluster/vcluster` wraps a host provider and exposes `Host()` and `Names()`. How its API server is
  reached is an `Exposure` interface: port-forward, its own load balancer, or a pool slot. The
  Lease-per-slot claim protocol is a public primitive, so an embedder can supply its own pool. TLS
  always verifies against the vcluster's CA; skip-verify is never a fallback.
- Providers implement the cluster-providers Go interface (§13), shared with kind-compose, and are
  chosen at run time (§14). kind-aws gains a public `provider` package as an upstream change.

### 4.5 `secret.Plan`: the stateful phase before render (B3)
- `secret.Plan(ctx, spec, Deps{Reader, Clock, Rand, Sources}, Selection)` → `SecretPlan`.
- It reads what already exists in the cluster, and mints only what is missing or must rotate. It
  owns the rule that refuses to rotate a TLS pair when a consumer of that pair is outside the
  selection.
- `SecretPlan` exposes fingerprints and shapes, which render hashes for rollouts. Values are
  redacted in `String`, `MarshalJSON` and every event, so `plan` and `diff` never print a secret.
- Applying it is server-side apply, with no delete-then-recreate gap.

### 4.6 `render.Render` (pure)
- Inputs: `*stack.Spec`, `*secret.SecretPlan`, image refs, `Capabilities`, extensions.
- **`Plan` has two scopes** (B1):
  - `Workload`: objects in the environment's cluster, by level.
  - `Host`: objects on the host when the environment is layered, such as host LoadBalancers, chaos
    aimed at pod twins (through `NameMap`), workload-identity associations and exposure bindings.
- A `Unit` holds one service's objects with its readiness rule and per-service timeout. Jobs are
  marked re-runnable (delete and recreate on a template change). CRDs are marked wait-for-Established.
- **Extensions contribute; they don't mutate** (S2):
  ```go
  type Extension interface {
      Name() string
      Decoder() stack.ExtensionDecoder                       // strict settings, at load
      Contribute(spec *stack.Spec, caps capability.Capabilities,
                 settings any) ([]Contribution, error)        // objects + scope + level + readiness
  }
  ```
  Validation that needs capabilities happens in `Contribute`, before anything is applied.
- `Plan`'s fields are unexported, with read-only accessors and a stable serialized form for diff
  and dry-run, so its internals can change without a major version (S10).

### 4.7 `apply`: ApplySet, prune, readiness (B4, S5)
- **ApplySet** (kubectl's KEP-3659 scheme), one per scope:
  1. Before applying, the parent records the union of old and new kinds and namespaces (widen).
  2. Objects are applied with the ApplySet label.
  3. Objects that dropped out are pruned.
  4. The parent is narrowed to the new set.
  - A crash at any point leaves the parent listing a superset, so nothing leaks.
  - The host scope's parent lives on the host, so it survives deleting the vcluster.
- **Server-side apply without forcing over unowned objects.** On a conflict with an object missing
  our labels, it refuses with a typed error unless `Adopt` is set.
- **Teardown** deletes from the ApplySet parent, then the owned namespaces. If the parent is missing
  or corrupt, a fallback sweep runs over all kinds from discovery in owned namespaces. A partial
  read is never "nothing there".
- **Namespace safety:**
  - Names that sanitize to the same value are refused.
  - A `Protect(namespace)` hook guards namespaces the embedder reserves.
  - Terminating namespaces are waited out when creating.
  - A load-balancer finalizer can be removed only when the object's own state allows it.
- **Readiness:** per kind and per service. `*NotReadyError` carries pod reasons and image-pull
  failures.
- **Sleep and wake** read levels from the stamped level label, so `Wake(ref)` works without the
  stack.
- An optional `ContextPolicy` guard refuses mutation on contexts the embedder marks protected (for
  example production). None is set by default.

### 4.8 `inspect`: list, classify, describe (S5)
- `List(ctx, session, identity)` returns environments with a status: healthy, degraded, residue,
  paused, terminating or unknown.
- `*ScanError{Answered}` reports a partial read.
- A `Foreign` predicate the embedder supplies marks environments created by another tool.
- `Describe(ref)` returns per-service selector, controller and ports from cluster labels alone,
  without the stack. That is what a chaos-lab provider and an in-process descriptor need.

### 4.9 State helpers, public (S6)
- `kubeconfigstore`: upsert and remove contexts under a lock, atomically, never changing the
  current context.
- `portstore`: the per-machine port record. Corrupt is never treated as empty; it is versioned and
  written with fsync+rename under a lock.
- The fragment lock is stack-fragments' own public `lock` package, under a cross-process lock
  (§12).
- Each takes explicit paths. The CLI decides the paths; an embedder may choose others.

### 4.10 `rigging.Engine`

```go
eng, err := rigging.New(rigging.Options{
    Identity:   identity.Default(),
    Providers:  map[string]cluster.Provider{"kind": kindP, "existing": exP},
    Isolation:  vcluster.Layer(vcOpts),          // used when a stack asks for isolation (S1)
    Builder: b, Keychain: kc, Secrets: srcs, Composer: comp,
    Extensions: exts, Ports: portStore, Events: sink, Clock: clk, Rand: rnd,
})
p, err := eng.Plan(ctx, stack, rigging.PlanOptions{Name: "demo", Owner: "alice"}) // never creates
res, err := eng.Up(ctx, p)       // ensure cluster → build missing images → apply secrets → apply
err = eng.Down(ctx, ref)
```

## 5. Identity and the naming contract (B6)

```go
type Identity struct {
    Name   string // field manager, managed-by, "<name>-" namespaces, "<name>/" contexts
    Domain string // label and annotation keys, API group
    PartOf string // optional app.kubernetes.io/part-of on first-party services
}
func Default() Identity // {"rigging", "rigging.io", ""}
```

- **The naming contract is versioned and golden-tested inside the library.** It covers every derived
  name: label and annotation key suffixes, the namespace formula and length cap, object names,
  immutable selector labels, the hash encodings and the ApplySet parent's name. Changing any of them
  is a breaking change of the contract.
- An embedding tool with live environments has two options, which is decision 1 in §11:
  - **Conform:** run a one-time check that compares its live names with the contract for its
    Identity. Where they match, environments upgrade in place.
  - **Recreate:** a documented teardown and re-up, since selectors are immutable and a mismatch would
    otherwise fail or roll every pod.

## 6. The CLI (`command/`)
- Nomad layout: one type and file per command, embedding `Meta`; a `hashicorp/cli` factory;
  `jessevdk/go-flags`; hand-written help.
- Commands: `up`, `down`, `plan` (diff, dry-run), `status`, `list`, `describe`, `forward`,
  `sleep`, `wake`, `logs`, `validate`, `fmt`, `cluster {create,delete,list}`,
  `fragments {update,list}`, `plugins ...`.
- It chooses the paths (`stack.yaml`, `stack.local.yaml`, `backends.yaml`, config and state
  directories) and
  reads the environment. It maps signals to cancellation, with a second signal forcing exit, and
  renders events and errors as text and exit codes.
- Its help, docs and AST tests use exact-token matching, and are shown to be able to fail.

## 7. Plugins
- hashicorp/go-plugin over gRPC, managed by plugin-registry. Each plugin kind has its own
  handshake, the wire format only gains fields, and errors are typed status details.
- Our own cluster providers and engines are not plugins: they register in-process and are chosen
  at run time (§14). Plugins are for third parties: a `cluster` plugin kind (an adapter registered
  as one more provider) and `fragment-source` (§12). Renderer extensions are in-process Go values.
- plugin-registry must first: stop reading `CI` and `GITHUB_TOKEN` itself; scope the token to its
  own host; support more than one host name.

## 8. Testing
- **Unit** (no cluster, no docker):
  - `stack` tables, goldens and fuzzing.
  - `render` whole-plan goldens.
  - `secret` tests with a fake clock and randomness.
  - The architecture tests: the import graph, and no process access outside `command/`.
- **envtest tier** (S7): a real kube-apiserver and etcd, no docker. It covers apply's server-side
  apply, ApplySet prune, conflicts and adoption, and teardown, which fakes can't model faithfully.
  `go test ./...` runs it when the binaries are present and skips it otherwise; CI always has them.
- **e2e and conformance:** pull requests run on kind only; a nightly job runs the engine ×
  provider grid; eks runs nightly or by manual trigger (§15).

## 9. How an embedding tool uses it
- It passes its `Identity`, and conforms to the naming contract or recreates (§5).
- It supplies its organization's features as `render.Extension`s, a vcluster `Exposure`, slot
  pools, `cluster.Provider`s, a `Keychain` and `TagResolver`, `secret.Source`s, and the
  `Protect`, `ContextPolicy` and `Foreign` hooks.
- It converts its own stack format into `stack.Stack`.
- chaos-lab reaches it through stack-spec's engine contract and its one generic provider (§14):
  - Provision = Plan + Up.
  - Attach = `inspect.Describe`.
  - Teardown = Down.

## 10. Build order (S8)
`Plan`'s shape is fixed in step 3, against fixtures that include its hardest inputs.

1. **stack-spec v0** (its own repository, §14): the neutral model, the typed engine-block
   mechanism, the engine contract and the backends package. It comes first because k8s-rigging's
   stack language is built on it (§14.1).
2. `identity` (with the naming-contract golden), `capability`, `stack` (loads `stack.yaml` as the
   stack-spec model plus its `kubernetes:` block, merges, validates), and the architecture tests.
3. `stack.Resolve`, `portstore`.
4. `secret.Plan` and `render` together. Fixtures cover a layered vcluster, an extension, generated
   TLS and Jobs, so both scopes and `Contribution` exist from the start.
5. `apply` with ApplySet, readiness and teardown, on the envtest tier.
6. `cluster/existing`, `inspect`, `rigging.Engine` (Plan, Up, Down, List), implementing
   stack-spec's engine contract.
7. CLI: `validate`, `plan`, `up`, `down`, `list`, `status`, `describe`, reading `backends.yaml`.
   **First release v0.1.0.**
8. **The first embedding tool adopts one area** (render or apply) behind its own pin test. What it
   finds goes back into stack-spec v0 and the library API before either is relied on further. A
   library API designed without a real consumer is usually wrong; this is where that is caught.
9. `image`, then `forward` and `kubeconfigstore`.
10. `cluster` as a client of cluster-providers v0 (§13), using its `kind` and `vcluster` reference
    providers.
11. kind-aws as the first separate-module provider (its §13 changes land first), `image/ecr`,
    `secret/sops`. The add-on split, k3s and eks follow on the cluster-providers track.
12. **kind-compose implements the engine contract**, the second engine. stack-spec and
    cluster-providers reach v1 only after this (§15).
13. stack-fragments reaches its first release (its own track, §12), then the `fragment` adapter
    here. Until then the stack language rejects `use:`, because no `Composer` is supplied.

## 11. Decisions for Blair
1. **Live environments of an embedding tool:** conform to the naming contract and upgrade in place,
   or recreate once (§5). Conforming is preferred if the check shows the names match.
2. **Schema:** a fresh `v1alpha1`, now stack-spec's model plus a `kubernetes:` block (§14.1),
   keeping the proven shape (recommended).
3. **Fragments: decided.** Their own open-source project, `stack-fragments` (§12); k8s-rigging
   keeps only the adapter. Open: start it fresh (recommended, as k8s-rigging was) or rename
   kind-fragments, which keeps its history and issues.
4. **First release scope:** steps 1–7 (recommended), or wait for images.
5. **Drop the docker-compose output backend** (recommended).
6. **sops** as an optional subpackage (recommended).
7. **envtest** as a test dependency (recommended: it is the only faithful test of server-side apply
   and prune short of a real cluster).
8. **Cluster providers: decided.** Their own project, `cluster-providers` (§13).

## 12. stack-fragments (a separate project)

Reusable, shared service definitions are their own open-source project,
`github.com/blairham/stack-fragments`, because three tools need the same thing: kind-compose
(compose stacks), k8s-rigging (Kubernetes stacks) and any tool that embeds either. One fragment
format and one registry, so a fragment is published once.

It is built the same way: from scratch, nothing copied, keeping the strongest ideas from the
fragment systems that exist today and fixing their weak points.

**In stack-fragments**
- The fragment document: typed inputs (default, required), features, capabilities, `requires:`
  with ordering, secrets passed as references, never values, and a `minVersion`.
- A **placement allowlist**. A fragment carries a service's contract only: never placement, host
  files, host environment, privileged mode or devices.
- Input binding and **structured rendering** to a neutral service model: data, never text
  templates, so an input or output cannot inject keys. Render size and time limits.
- Layered settings with a record of which layer set each value; name ownership per instance.
- The lock file, under a cross-process lock, written atomically and deterministically.
- Sources: git (with argument-injection guards, and `self` meaning the publishing repository at the
  same pin), and OCI with signatures and the signer recorded in the lock. Both sit on
  plugin-registry; `fragment-source` is its plugin kind.
- The same rules as §2: no process access, ctx cancellation, typed errors, public packages.

**In each consumer:** mapping the neutral service model to its own format. k8s-rigging's
`fragment` adapter maps to `stack` types, kind-compose's maps to compose. A mapping refuses what its
backend cannot honor and never drops it silently.

**One model for the whole ecosystem (decided).** The neutral service model lives in stack-spec (§14),
and stack-fragments renders to it. chaos-lab's `RigSpec` (the environment a scenario declares) adopts it, so a
scenario's environment means the same thing on every engine. chaos-lab's compose rendering moves
to kind-compose's mapping. From v1 the model only ever gains fields, because chaos-lab's wire contract
depends on it; until then it may break (§15). In the same wire change chaos-lab renames `RigSpec`
to `Stack`: it is no longer a "rig" spec, and "rig" would read as one engine's when chaos-lab works
with every engine. The contract breaks once, not twice.

**The hard part** is the neutral service model. It says only what every backend can honor, and
anything backend-specific goes in a typed, namespaced block a backend opts into.

**Timing.** Its own track, in parallel. k8s-rigging's steps 1–12 do not wait for it, and
k8s-rigging's step 13 needs its first release. kind-compose moves to it after that.

## 13. Cluster providers (a separate project)

Name: `cluster-providers` (`github.com/blairham/cluster-providers`), decided.

**Why separate.** kind-compose and k8s-rigging both need someone else to make the cluster:
- kind-compose already has a gRPC target-provider contract. Its provider drives kind-aws by running
  its CLI and parsing output and stderr, and carries its own vcluster code.
- k8s-rigging needs the same contract.

Extracting it means each provider (kind-aws, k3s, vcluster) is written once and works under both
tools.

**In the project**
- **The contract:** a Go interface, registered in-process and chosen at run time (§14). A gRPC form
  for third-party plugins comes later; its wire format would only ever gain fields. Calls:
  - `Lookup` (read-only, `NotFound`)
  - `Ensure` (create or adopt, idempotent)
  - `Delete` (only what it owns)
  - `Describe`
  - workload-identity grants (which ServiceAccount gets which role)
  - typed Capabilities and typed errors (status details, never stderr)
- **Layering:** a provider may sit on a host. It reports the host and a name map (workload object to
  host object), so a consumer can place host-side objects.
- **A public Go SDK** for writing providers, and a **public host-side client** with a `Session`
  that owns any port-forward and closes cleanly.
- **Reference providers:**
  - `kind`: minimal, for users without a cloud.
  - `vcluster`: the layered provider that wraps any host. Its API server is reached through a
    pluggable `Exposure` (port-forward, the host's own LoadBalancer, or a pool slot). The
    Lease-per-slot claim protocol is a public primitive, so a tool can bring its own slot pool.
    vcluster's TLS is always verified against its CA. The upstream chart is vendored, and only the
    overrides are ours.

**Cluster add-ons (decided).** Chaos Mesh, Prometheus and the service stand-ins live here, as
add-ons any provider can install, instead of inside one chaos-lab provider. This project defines
the add-on interface; the EKS-like add-ons are kind-aws's (§13.1).

**Main module or its own module.** A provider is in the main module when it is light and everyone needs it: `existing`,
`kind`, and `vcluster`. vcluster wraps any host, and that layering is part of the protocol, so it
is written and tested with it. If vcluster's install needs the Helm SDK, it is a separate Go module
in this repository, so a consumer that does not use it never pulls Helm. A provider is its own Go module when
it carries heavy or cloud-specific dependencies: kind-aws, k3s and eks. All register in-process; our
CLIs import every one, and the backend or a flag picks (§14).

| Main module | Own module |
|---|---|
| existing, kind, vcluster (layered) | kind-aws, k3s, eks (attach first) |

**Implemented by:** kind-aws (EKS-like), a k3s provider (rebuilt from k3s-provider's good parts:
digest-pinned image, fixed-IP network, label-based cleanup, run record written before create;
fixing its free-port race and remote-docker address), and the reference providers above.
k3s-provider's chaos-lab provider is retired once this lands.

**The eks provider (attach first).** It attaches to EKS clusters that already exist:
- Lookup and connection through the EKS API, with token auth, not a hand-made kubeconfig.
- Workload-identity grants as real Pod Identity associations, through the same grant contract as
  kind-aws. One stack's identity settings then work on both, locally and in the cloud.
- Typed capabilities: load balancer controller, storage classes, zones.

`Ensure` refuses to create, with a typed error. Making EKS clusters (VPCs, node groups, cost) is
Terraform's or eksctl's job; creation is added later only on real demand, and only for clusters it
owns, labeled and deleted by label. It is its own Go module here, so the AWS SDK
never reaches the core. It comes after kind-aws, which proves the grant contract locally first.

**The reference setup, local and remote:** a vcluster per environment on an EKS-shaped host. The
host is kind-aws on a laptop and eks in the cloud.

**Used by:** k8s-rigging (`cluster` becomes a thin client of this project) and kind-compose (its
target-provider contract moves to this one). chaos-lab keeps its own higher-level `Environment`
contract, served by one generic provider over any engine and cluster (§14).

**The reference local setup: a kind-aws host with a vcluster per environment.** It reproduces an
EKS cluster with a virtual cluster per environment, on a laptop:
- kind-aws already creates Pod Identity associations on the host for workloads inside a vcluster.
- Its load-balancer controller serves as the vcluster's `Exposure`.

**What kind-aws needs.** The main change is an entry point that speaks this protocol. Then these
fixes:
- Pod Identity fails closed.
- The home-directory mount is opt-in.
- MSK Serverless is offered (`AllMSK`).
- JSON output and stable exit codes for its CLI.
- An end-to-end CI job.
- Zone and instance-type node labels.

### 13.1 kind-aws splits: the EKS-like add-ons work on any cluster (decided)

kind-aws does two jobs today:
1. **It makes a cluster:** kind nodes, node groups, zones.
2. **It makes that cluster behave like EKS:** the Pod Identity webhook and agent, the load-balancer
   and ALB controllers, gp2/gp3 storage classes, CoreDNS rewrites, and stand-ins for RDS, MSK,
   ElastiCache, S3 and ECR.

The second job is the valuable one, and none of it depends on kind. It becomes an **EKS-like add-on
bundle**: a public Go module of its own in kind-aws (`kind-aws/addons`), with few dependencies,
that installs through cluster-providers' add-on interface onto any cluster.
- **kind-aws** is kind plus the bundle; nothing changes for its users.
- **k3s plus the bundle** is an EKS-like k3s, the bundle's first second consumer.
- **An existing cluster plus the bundle** gives an EKS-like CI cluster.

This is the case the "public when a second consumer needs it" rule was waiting for, and it opens
only the bundle, not all of kind-aws's `internal/`. The rest of kind-aws stays internal: freezing a
pre-1.0 API, or pulling its heavy dependencies into consumers, buys nothing.

**Not taken on:**
- A provider that creates real AWS infrastructure: that is Terraform's or eksctl's job, as above.
- Emulating more of the AWS API. LocalStack already covers that broadly. The stand-ins stay focused
  on what workloads in a cluster need: endpoints, credentials and IAM-shaped identity.

The repository name undersells the bundle once it is no longer only kind; a rename waits until a
second host actually uses it.

**Order:** kind-aws becomes a cluster provider first, then the bundle splits out, then the k3s
provider uses it, then the eks provider.

**Timing.** Its own parallel track. k8s-rigging steps 1–9 use only existing clusters and do not
wait. It has to exist before k8s-rigging step 10 (kind, vcluster) and step 11 (kind-aws), so no
provider is written twice. kind-compose moves to it after that.

## 14. Swap anything: backends, the engine contract, and run-time selection

**Principle.** A tool that runs environments (k8s-rigging's own CLI, chaos-lab, any embedding
tool) never cares which engine or cluster sits under it. The cluster and the engine are chosen at
run time, by a config file or a flag; every binary ships with every provider and both engines.

**Three layers, three contracts**

| Layer | Question | Contract | Implementations |
|---|---|---|---|
| Description | what runs | the neutral service model | one model, by hand or composed from fragments |
| Engine | how it runs | the engine contract (new) | k8s-rigging, kind-compose |
| Cluster | where it runs | cluster-providers (§13) | kind, kind-aws, k3s, eks, existing; vcluster on any |

**The engine contract.** A small interface every engine implements: `Up(model, session)`, `Down`,
`Status`, `Describe`, `Endpoints`; operations on running services (scale, restart, kill, logs, exec,
readiness); typed capabilities, typed errors and progress events. It lives with the neutral service
model in a small, slow-moving contract repository, `github.com/blairham/stack-spec` (decided), that depends on nothing else;
stack-fragments, both engines and chaos-lab depend on it.

**Backends.** A named, complete choice of cluster, engine and options. Backends live in their own
file, **never in the stack file**: the stack says what runs and is the same everywhere, while
backends say where and how, and differ by person and environment. A project-level `backends.yaml`
sits beside the stack, and a user-level one holds personal backends and defaults. Embedding tools
and chaos-lab read the same files without parsing anyone's stack.

```yaml
# backends.yaml
backends:
  local:     { cluster: { provider: kind } }
  local-aws: { cluster: { provider: kind-aws } }
  edge:      { cluster: { provider: k3s } }
  dev:
    cluster: { provider: eks, options: { name: dev, region: us-east-1 } }
    vcluster: true
    engine: k8s-rigging
default: local
```

- kind, kind-aws and k3s backends build their cluster; an eks backend runs on an existing cluster
  (§13).
- **Flags override any field for one run:** `--backend`, `--cluster`, `--engine`, `--vcluster`, and
  each provider's own options (`--region`). Precedence: flag, then the chosen backend, then project
  defaults, then user config, then the built-in default (`kind`). `plan` and `describe` show which
  layer set each value.
- **An environment records the provider and engine that made it.** `down`, `status` and chaos runs
  use that record; a flag that disagrees with it is an error, never a redirect to another cluster.
  Switching backends means recreating, explicitly.
- **Checked before anything runs.** Each provider and engine registers a name and a typed options
  schema; an unknown name or bad option is rejected with the list of what is available. The chosen
  combination is checked against the description's required capabilities (for example Pod
  Identity on plain kind) and refused up front, never silently degraded.

**Shared by every tool, with its own specifics.** Backends, flag binding (jessevdk/go-flags, as in
every CLI here), precedence and the backend record are one public package in stack-spec. Each
tool uses it and adds its own typed, namespaced block to a backend:
- chaos-lab: scenario defaults, chaos tooling, where run results go.
- an embedding tool: its own settings (team pools, credentials, anything organizational).

The library takes the resolved choice as a plain value; only CLIs read files and flags (§2).

**Registration.** Providers and engines register themselves, as `database/sql` drivers do. Heavy
ones (eks, kind-aws, vcluster if it needs Helm) are separate Go modules, so a library embedder
imports only what it wants; our CLIs import them all. No build tags. The out-of-process plugin
protocol is a later option for third-party providers only.

**One chaos-lab provider.** chaos-lab's per-engine Environment providers collapse into one generic
provider that takes any engine on any cluster. Its `Target` primitives (chaos-lab's own name for a running environment) are Kubernetes operations, and
both engines run on Kubernetes, so one implementation serves every combination. A separate
k8s-rigging-provider repository is no longer needed.

**Conformance.** One suite every engine must pass and one every cluster provider must pass. That
is what makes a swap behave the same, not just compile.

### 14.1 The stack file is stack-spec's model

There is one stack format, not one per engine. k8s-rigging's stack file **is** stack-spec's neutral
model, plus a typed `kubernetes:` block for what only a Kubernetes-native engine can honor
(StatefulSet details, probes, raw patches):

```yaml
# stack.yaml
services:
  db:
    image: postgres:17
    ports: [5432]
    kubernetes:            # engine block: k8s-rigging honors it, kind-compose refuses it
      kind: StatefulSet
      volumeClaim: { size: 5Gi }
```

- **Engine blocks are typed and namespaced** by stack-spec, so each engine knows which block is its
  own. An engine that meets a block it cannot honor refuses with a typed error, before anything
  runs; it never ignores the block.
- **The file is named by stack-spec, not by an engine**: `stack.yaml` (and `stack.local.yaml`). A
  stack named after one engine would argue against swapping engines.
- `stack` in this repository is the loader and validator for the model plus the `kubernetes:`
  block; it does not define a second language.

## 15. Rules for the whole family

**Contracts stay at v0 until two implementations prove them.** stack-spec and cluster-providers
are each designed from one first implementation, and a contract with one implementation is shaped
like it. So both stay at `v0`, with breaking changes allowed, until:
- stack-spec: two engines (k8s-rigging and kind-compose) and chaos-lab pass its conformance suite;
- cluster-providers: `kind` and at least one other provider pass its conformance suite.

Only then is `v1` cut, and from then on the contracts only ever gain fields.

**Versions are kept in step by rule, not by cleanup.**
- Depend only on tagged releases, never a pseudo-version.
- Renovate bumps every family dependency.
- Each repository's CI runs the conformance suites of the contracts it implements, against their
  latest release.

**What swapping guarantees.** Swapping a cluster or an engine guarantees exactly what the
conformance suites check: services come up, are reachable at their endpoints, become ready, and
respond to scale, restart, kill, logs and exec. It does not make engine semantics identical:
compose and Kubernetes-native genuinely differ in restart policy, rollout and update order. The
documentation states each difference rather than implying identical behavior.

**The test matrix has a budget.**
- Pull requests run on kind only.
- A nightly job runs the engine × provider grid.
- eks runs nightly or by manual trigger, never on every pull request.
