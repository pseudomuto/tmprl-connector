# `tmprl-connector`

[![CI](https://github.com/pseudomuto/tmprl-connector/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/pseudomuto/tmprl-connector/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/pseudomuto/tmprl-connector.svg)](https://pkg.go.dev/github.com/pseudomuto/tmprl-connector)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

tmprl-connector connects customers' Kubernetes clusters (sites) to a central platform. Customers register their sites
with the platform, an operator in each site's cluster checks in with it, and the platform sends sites tasks to run,
which the operator runs as Kubernetes Jobs under the site's own rules.

It has three parts:

- **The control plane**, a multi-tenant gRPC API that users call with OIDC tokens (through [Dex](https://dexidp.io)) to
  manage accounts, identity providers, sites, and tasks, and to issue each site's first certificate.
- **The data plane**, a gRPC API that sites call with their client certificates to send heartbeats (whose responses
  deliver their tasks), report on those tasks, and renew their certificates.
- **The operator**, which runs in each site's cluster, talks to the data plane as that site, and runs the tasks it's
  given.

The two planes never talk to each other directly; everything between them goes through [Temporal](https://temporal.io).

![Architecture](docs/architecture.excalidraw.svg)

## Documentation

| Where                                               | What                                                                     |
| --------------------------------------------------- | ------------------------------------------------------------------------ |
| [Architecture](docs/architecture.md)                | What runs where, what talks to what, and what you supply                 |
| [Playbooks](docs/playbooks/README.md)               | Step-by-step procedures for platform admins, customers, and developers   |
| [Architecture decision records](docs/adr/README.md) | What we decided, why, and what we turned down                            |
| [Contributing](.github/CONTRIBUTING.md)             | Setting up, every `dev` command, the project layout, and generated files |
| [Agent guide](AGENTS.md)                            | Package boundaries, security invariants, and conventions                 |

## Trying it locally

The project uses [dev](https://github.com/pseudomuto/dev) for its tools and tasks:

```sh
dev up    # install the tools and create the local kind cluster
dev tilt  # deploy everything into it, redeploying as the code changes
dev build # build ctl, the command line client, into dist/
```

Then follow [Running it end to end locally](docs/playbooks/local.md) to create an account, register a site, and connect
the operator.

## License

[MIT](LICENSE)
