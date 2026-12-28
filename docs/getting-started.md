# Getting started

This brings a two-service stack up on a local [kind](https://kind.sigs.k8s.io) cluster, reads it
back, and tears it down. Any cluster you can reach with a kubeconfig works the same way.

## 1. Install

```sh
go install github.com/blairham/k8s-rigging/cmd/k8s-rigging@latest
```

Or download a signed archive from the [releases](https://github.com/blairham/k8s-rigging/releases)
and [verify it](../SECURITY.md#verifying-a-release).

## 2. A cluster

```sh
kind create cluster --name dev
```

kind adds the context `kind-dev` to your kubeconfig. k8s-rigging reads that kubeconfig and never
changes its current context.

## 3. A stack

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
    image: nginx:1.27
    ports: [{container: 80, name: http}]
    dependsOn:
      db: {condition: ready}
```

and `backends.yaml` beside it:

```yaml
backends:
  dev:
    cluster:
      provider: existing
      options: {context: kind-dev}
default: dev
```

## 4. Check it

```sh
k8s-rigging validate
```

`validate` needs no cluster. Every problem is reported at once, by file, line and column: misspell
`image` and it answers `stack.yaml:20:5: services.web.imag: unknown field "imag"`.

```sh
k8s-rigging plan
```

`plan` reads the cluster and shows every object and Secret `up` would make, changing nothing.
Secret values are never printed, only fingerprints.

## 5. Bring it up

```sh
k8s-rigging up
```

`up` applies the plan and returns once every service is ready. `web` waits for `db`. Progress goes
to standard error and the services' addresses inside the cluster to standard output:

```text
db  tcp://db.rigging-demo.svc:5432
web  tcp://web.rigging-demo.svc:80
```

The environment lives in the namespace `rigging-demo`. Run it again
after editing the stack: it changes only what changed and removes what was dropped.

## 6. Read it back

```sh
k8s-rigging status      # each service's state
k8s-rigging list        # every environment on the cluster
k8s-rigging describe    # the backend that runs it, and what each service is made of
```

These read the cluster's labels alone. With `-env demo`, `status` needs no stack file at all.

## 7. Tear it down

```sh
k8s-rigging down
kind delete cluster --name dev
```

`down` removes only what carries the environment's labels.

## Next

- [Stack file reference](reference/stack-file.md): the `kubernetes:` blocks.
- [CLI reference](cli.md): every command and option, including `-owner`, which lets two people
  run environments of the same name on one cluster.
