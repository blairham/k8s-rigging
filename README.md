# k8s-rigging

A Go library for running a multi-service development environment on Kubernetes from one
declarative stack file: validate the stack, render it to manifests, build its images, deploy it
into a cluster (or a vcluster of its own), forward its ports to your machine, and take it all down
again.

> **Status: pre-release.** The repository is set up and the code is on its way; there is nothing to
> import yet. The first release, `v0.0.0`, is the first one with an API.

## What it will contain

| Package area | What it does |
|---|---|
| stack schema | the stack file's types, defaults and validation |
| render | a stack to Kubernetes objects: Deployments, Services, Ingress, config |
| build | the stack's images, with registry auth through an injected keychain |
| deploy | server-side apply of the rendered objects, and their removal |
| cluster, vcluster | the cluster a stack runs in, or a vcluster per environment |
| scale | scaling a stack's workloads up and down |
| localports | forwarding a stack's ports to `127.0.0.1` |
| rigs | named, isolated copies of a stack side by side ("rigs") |
| fragments | reusable pieces of stack, resolved by reference |

## Identity

Everything the library creates is marked as its own, so it never touches what it did not create.
The defaults are:

| | Default |
|---|---|
| API group and label/annotation prefix | `rigging.io` |
| server-side apply field manager | `rigging` |
| kube context prefix | `rigging/` |
| stack file | `rigging.yaml` |

A tool that embeds the library passes its own identity instead, so its existing stacks and
running environments keep their names.

## Related

- `k8s-rigging-provider` will run [chaos-lab](https://github.com/blairham/chaos-lab) scenarios
  against an environment k8s-rigging deploys, as
  [kind-compose-provider](https://github.com/blairham/kind-compose-provider) does for
  kind-compose.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Security issues go through [SECURITY.md](SECURITY.md).

## License

[Apache 2.0](LICENSE).
