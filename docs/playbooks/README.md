# Playbooks

Step-by-step procedures for running tmprl-connector. Each one says who runs it, what they need first, the steps, and how
to check it worked. They describe the system as it is today; update them in the same change as anything they cover.

## Developers

| Playbook                                  | When                                                                                      |
| ----------------------------------------- | ----------------------------------------------------------------------------------------- |
| [Running it end to end locally](local.md) | Trying the whole flow in kind: an account, its provider, a site, and a connected operator |

## Platform admins

Platform admins run the API servers and hold global admin (an admin role on the `platform` account).

| Playbook                                              | When                                                                         |
| ----------------------------------------------------- | ---------------------------------------------------------------------------- |
| [Initial deployment](admin/initial-deployment.md)     | Standing up the Dex broker, control plane, and data plane for the first time |
| [Adding a new customer](admin/adding-a-customer.md)   | Onboarding a company: creating its account and its first identity provider   |
| [Running a task](admin/running-a-task.md)             | Asking a customer's site to run a one-off task and reading its outcome       |
| [Checking site health](admin/checking-site-health.md) | Finding unhealthy sites across customers and reading one site's changes      |

## Customers

Customers are account admins: users whose token carries an admin role claim on their account's identity provider.

| Playbook                                                                            | When                                                               |
| ----------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| [Deploying the operator and registering a site](customer/deploying-the-operator.md) | Creating a site, issuing its certificate, and running the operator |

## Conventions

- Customer steps use `ctl`, the command line client for the control plane. Build it from a checkout of this repo with
  `dev build` (it lands in `dist/ctl`) or `go build -o ctl ./controlplane/cmd/ctl`, and put it on your `PATH`. Prefer
  `dev build`: a plain `go build` skips the version ldflags. `ctl --help` lists the commands: `login`, `logout`, `use`,
  `contexts`, `whoami`, `sites`, `providers`, and `tasks`, plus `admin` when the current context is a global admin's.
  `ctl whoami` shows the roles the control plane sees for you.
- `ctl login --account <account-id> --url <auth publicUrl>` signs you in through your browser and saves a context. The
  URL defaults to `https://localhost:18444` (the kind cluster), and `--ca-file` adds root certificates to trust when the
  control plane's certificate isn't publicly trusted. Contexts live in `$TMPRL_CTL_CONFIG`, else
  `$XDG_CONFIG_HOME/tmprl/ctl.yaml`, else `~/.config/tmprl/ctl.yaml` (mode 0600), and hold tokens, so treat the file
  like a credential. `ctl contexts` lists them, `ctl use <name>` switches the current one, `--context <name>` picks one
  for a single command, and `ctl logout [name]` clears its tokens (`--forget` removes the context). `-o table|json|yaml`
  picks the output format.
- Admin steps use `ctl admin` (`accounts`, `providers`, `sites`, and `tasks`), which works only in a global admin's
  context: sign in with `ctl login --account platform --url <auth publicUrl>` as a user with an admin claim on the
  platform account's identity provider, and check that `ctl whoami` lists `GLOBAL_ADMIN`. `ctl admin --help` works in
  any context. Where `ctl` has no command, steps use [`buf curl`](https://buf.build/docs/reference/cli/buf/curl/), which
  the repo already pins. The servers serve reflection, so no proto files are needed. Pass `--reflect-header '*'` so
  reflection requests carry the token.
- `$DP` is the data plane's URL.
- Fallback: if you need a token by hand (for `buf curl`, say), run the OIDC authorization code flow (with PKCE) against
  `<auth publicUrl>/auth`, the control plane's auth listener, which proxies login to Dex. Dex has no ingress of its own,
  and users never present their own identity provider's tokens to the control plane. Use the account's Dex client as the
  client ID, `acct-<account-id>` (`acct-platform` for global admins); it's a public client with no secret, and Dex
  accepts only loopback redirects (`http://localhost:<port>/callback`) for it. Ask for the scopes
  `openid federated:id groups email`: without `federated:id`, the control plane rejects the token.
  `scripts/dev-token.sh` gets one in the kind cluster.
