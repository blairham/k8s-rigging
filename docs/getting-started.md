# Getting started

k8s-rigging is a library and an engine plugin; it has no command of its own. This brings a
two-service stack up on a local [kind](https://kind.sigs.k8s.io) cluster through a host that runs
the plugin, [kind-compose](https://github.com/blairham/kind-compose), and then shows the same
lifecycle from Go.

## 1. A stack

In an empty directory, `stack.yaml`:

```yaml
apiVersion: v1alpha1
name: demo
kubernetes:
  secrets:
    db-password:
      generate: {length: 32}
services:
  db:
    image: postgres:17
    ports: [5432]
    volumes: [{type: volume, source: data, target: /var/lib/postgresql/data}]
    secrets:
      POSTGRES_PASSWORD: {ref: db-password}
    readiness:
      exec: [pg_isready, -U, postgres]   # web's dependsOn waits for it
    kubernetes:
      kind: StatefulSet
      storage: {size: 1Gi}
  web:
    build: {context: web}                # built, pushed to the cluster's registry, and run
    ports: [{container: 80, name: http}]
    dependsOn:
      db: {condition: ready}
```

with `web/Dockerfile`:

```dockerfile
FROM nginx:1.27
```

## 2. A backend

`backends.yaml` beside it names the cluster and the engine:

```yaml
default: dev
backends:
  dev:
    cluster:
      provider: kind
      options: {registry: true}   # a local registry the nodes pull built images from
    engine: k8s-rigging
```

## 3. Up, read back, down

```sh
kind-compose up        # makes the cluster, builds web, applies, waits for every service
kind-compose ps        # each service's state
kind-compose down -v   # removes the environment, its volumes, and the cluster it made
```

kind-compose downloads the signed `stack/engine/k8s-rigging` plugin, checks its signature, and
runs it on a session to the cluster. The environment lives in the namespace `rigging-demo`; run
`up` again after editing the stack and only what changed is changed. k8s-rigging never changes
your kubeconfig's current context, and removes only what carries the environment's labels.

## 4. The same from Go

[`examples/lifecycle`](../examples/lifecycle/main.go) is a short program that loads a stack and
runs the engine on the cluster a kubeconfig names: `Up`, `Status`, `Describe` and `Down`, the calls
a host makes. Point it at a scratch cluster:

```sh
kind create cluster --name scratch --kubeconfig ./scratch.kubeconfig
go run github.com/blairham/k8s-rigging/examples/lifecycle@latest -kubeconfig ./scratch.kubeconfig -dir .
kind delete cluster --name scratch
```

It builds nothing (it passes no `Builder`), so give it a stack whose services all have an `image`.

## Next

- [Stack file reference](reference/stack-file.md): the `kubernetes:` blocks and the model fields
  this engine honors.
- [Packages](architecture/packages.md): what each package does, for embedding the library.
