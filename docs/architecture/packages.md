# Packages

k8s-rigging is a library and an engine plugin. The plugin (`plugins/k8s-rigging`) and the example
program (`examples/lifecycle`) are built only on the public packages below, so a tool that embeds
the library can do anything they do.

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
| `image` | builds a stack's images with docker buildx, tags each by its content, and pushes the ones a registry lacks, with an injected keychain and no provider-specific code; `InCluster` runs a registry in the cluster for one with none |
| `inspect` | reads environments back from a cluster by their labels alone: which exist, their health, and what each service is made of |
| `rigging` (the root) | `Engine`, which implements stack-spec's engine contract (check, up, down, status, describe, endpoints, scale, restart, kill, logs, exec) and passes its conformance suite, plus `Plan` and `List` |
| `plugins/k8s-rigging` | the engine as a stack-spec plugin binary, its own module, on the packages above alone |
| `examples/lifecycle` | a program that loads a stack and runs the engine's lifecycle on a cluster: what a host does |

## Rules the tests enforce

`architecture_test.go` checks these, and `TestArchitectureCanFail` shows each check firing:

- **The import graph.** Every package is listed with the in-module packages it may import.
  `identity`, `capability` and `portstore` import only the standard library; `secret` and `render`
  add the Kubernetes API types but never a client; only `apply`, `cluster`, `inspect` and the root
  talk to a cluster, through clients built from an engine session.
- **Only the CLI touches the process.** No environment reads, standard streams, exits, signals,
  working directory or home directory anywhere else. Callers pass everything in, and a
  `context.Context` is the only way to cancel.
- **No package-level `var`.** Defaults are functions and sentinel errors are constants.
