# Command reference

<!-- Generated from the commands' own help by `make docs`. Do not edit by hand. -->

```text
k8s-rigging <command> [options]
```

Options take one dash or two (`-env=web`, `--env=web`). Errors go to standard
error. The exit code is 0 on success, 1 on an error, 2 for a wrong command line,
and 130 when a second interrupt stops a command at once.

| Command | What it does |
| --- | --- |
| [`validate`](#validate) | Check a stack file without a cluster |
| [`plan`](#plan) | Show what up would make, changing nothing |
| [`up`](#up) | Bring an environment up and wait for it to be ready |
| [`status`](#status) | Show the state of each service |
| [`down`](#down) | Remove an environment |
| [`describe`](#describe) | Show what an environment is made of |
| [`list`](#list) | List the environments on the cluster |
| [`version`](#version) | Print the version |

## validate

Check a stack file without a cluster.

```text
Usage: k8s-rigging validate [options]

  Check the stack: the model, then its kubernetes: blocks, as the engine
  would before running it. When a backends.yaml is present, or a backend
  option is given, the backend is checked too. Nothing is contacted:
  validate needs no cluster.

  Every problem is reported, located by file, line and column. The exit
  code is 0 when there are none.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## plan

Show what up would make, changing nothing.

```text
Usage: k8s-rigging plan [options]

  Show every object up would apply, by scope and level, and every Secret
  it would make, with fingerprints in place of values. plan reads the
  cluster (its ID, its capabilities and the Secrets already there) and
  never changes it.

Options:

  -json
    Print the plan as JSON.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## up

Bring an environment up and wait for it to be ready.

```text
Usage: k8s-rigging up [options]

  Bring the stack up as an environment, and return once every service is
  ready and every Job has finished. Running it again changes only what
  changed in the stack, and removes what was dropped from it.

  Progress goes to standard error; the services' addresses inside the
  cluster go to standard output. An interrupt stops at the next step and
  leaves what was applied in place: run up again to finish, or down.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## status

Show the state of each service.

```text
Usage: k8s-rigging status [options]

  Show each service's state (pending, running, ready, failed or
  completed), its ready and desired replicas, and what it is waiting for.
  It reads the cluster alone, so it needs no stack file when -env is
  given. An environment that does not exist is an error.

Options:

  -json
    Print the status as JSON.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## down

Remove an environment.

```text
Usage: k8s-rigging down [options]

  Remove the environment and everything it made, and wait for its
  namespace to go. Removal goes by the environment's labels, read from the
  cluster, so it needs no stack file when -env is given, and it never
  touches what the environment did not create. Removing an environment
  that does not exist succeeds.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## describe

Show what an environment is made of.

```text
Usage: k8s-rigging describe [options]

  Show the backend the environment runs on, and which layer chose each
  part of it (a flag, a backend, the project or user defaults, or the
  built-in default); then, for each service, the objects that exist for
  it and its addresses inside the cluster. It reads the cluster alone.

Options:

  -json
    Print the description as JSON.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## list

List the environments on the cluster.

```text
Usage: k8s-rigging list [options]

  List every environment on the cluster, from the cluster alone: no stack
  file is read. Each has a health: healthy, degraded (something failing or
  not ready yet), paused (scaled to zero), residue (a namespace with no
  workloads left), terminating, or unknown (it could not be read).

Options:

  -json
    Print the environments as JSON.

General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.

Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.
```

## version

Print the version.

```text
Usage: k8s-rigging version

  Print k8s-rigging's version. It is the same as k8s-rigging -version.
```
