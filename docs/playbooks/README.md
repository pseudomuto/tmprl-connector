# Playbooks

Step-by-step procedures for running tmprl-connector. Each one says who runs it, what they need first, the steps, and how
to check it worked. They describe the system as it is today; update them in the same change as anything they cover.

## Platform admins

Platform admins run the API servers and hold global admin (an admin role on the `platform` account).

| Playbook                                            | When                                                                         |
| --------------------------------------------------- | ---------------------------------------------------------------------------- |
| [Initial deployment](admin/initial-deployment.md)   | Standing up the Dex broker, control plane, and data plane for the first time |
| [Adding a new customer](admin/adding-a-customer.md) | Onboarding a company: creating its account and its first identity provider   |

## Customers

Customers are account admins: users whose token carries an admin role claim on their account's identity provider.

| Playbook                                      | When                                                             |
| --------------------------------------------- | ---------------------------------------------------------------- |
| [Deploying the operator and registering a site](customer/deploying-the-operator.md) | Creating a site, issuing its certificate, and running the operator |

## Conventions

- Customer steps use `ctl`, the command line client for the control plane. Build it from a checkout of this repo with
  `dev build` (it lands in `dist/ctl`) or `go build -o ctl ./controlplane/cmd/ctl`, and put it on your `PATH`. Prefer
  `dev build`: a plain `go build` skips the version ldflags.
  `ctl --help` lists the commands: `login`, `logout`, `use`, `contexts`, `sites`, and `providers`.
- `ctl login --account <account-id> --url <auth publicUrl>` signs you in through your browser and saves a context. The
  URL defaults to `https://localhost:18444` (the kind cluster), and `--ca-file` adds root certificates to trust when
  the control plane's certificate isn't publicly trusted. Contexts live in `$TMPRL_CTL_CONFIG`, else
  `$XDG_CONFIG_HOME/tmprl/ctl.yaml`, else `~/.config/tmprl/ctl.yaml` (mode 0600), and hold tokens, so treat the file
  like a credential. `ctl contexts` lists them, `ctl use <name>` switches the current one, `--context <name>` picks one
  for a single command, and `ctl logout [name]` clears its tokens (`--forget` removes the context). `-o table|json|yaml`
  picks the output format.
- Admin steps use [`buf curl`](https://buf.build/docs/reference/cli/buf/curl/), which the repo already pins. The
  servers serve reflection, so no proto files are needed. Pass `--reflect-header '*'` so reflection requests carry the
  token.
- `$CP` is the control plane's URL (e.g. `https://cp.example.com:8443`) and `$DP` the data plane's.
- `$TOKEN` is an ID token from the Dex broker. Users never present their own identity provider's tokens to the
  control plane. Admin steps take the token by hand: run the OIDC authorization code flow
  (with PKCE) against `<auth publicUrl>/auth`, the control plane's auth listener, which proxies login to Dex. Dex has
  no ingress of its own. Any OIDC client works:
  - the client ID is the account's Dex client, `acct-<account-id>` (`acct-platform` for global admins). It's a public
    client, so there's no secret, and it has no registered redirect URIs, so Dex accepts only loopback
    (`http://localhost:<port>/...`) or out-of-band redirects for the authorization code flow;
  - the redirect is a loopback URL, `http://localhost:<port>/callback`;
  - the scopes are `openid federated:id groups email`. Without `federated:id`, Dex leaves out the claim that names
    the user's connector, and the control plane rejects the token;
  - alternatively, trade an ID token from the user's upstream identity provider (issued to the connector's client ID,
    with the `profile` scope for its `name` claim) for one from Dex with token exchange, passing the client ID and
    `connector_id`. Dex returns the new token in `access_token`. `scripts/dev-token.sh` does this in the kind
    cluster.
