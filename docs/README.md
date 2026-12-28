# k8s-rigging docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** A stack up on a local kind cluster, read back, and torn down |

## Reference

| Doc | What it covers |
|---|---|
| [reference/stack-file.md](reference/stack-file.md) | The `kubernetes:` blocks, tokens, extensions and the identity |
| [cli.md](cli.md) | Every command and option, generated from the commands' help by `make docs` |

## Design

| Doc | What it covers |
|---|---|
| [architecture/packages.md](architecture/packages.md) | What each package does, and the import and process rules the tests enforce |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written.
