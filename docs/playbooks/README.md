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
| [Deploying the operator and registering a site](customer/deploying-the-operator.md) | Getting a service account certificate and running the operator (partly implemented) |

## Conventions

- Examples use [`buf curl`](https://buf.build/docs/reference/cli/buf/curl/), which the repo already pins. The servers
  serve reflection, so no proto files are needed. Pass `--reflect-header '*'` so reflection requests carry the token.
- `$CP` is the control plane's URL (e.g. `https://cp.example.com:8443`) and `$DP` the data plane's.
- `$TOKEN` is an ID token from the Dex broker. Users never present their own identity provider's tokens to the
  control plane. Nothing in this repo signs users in yet; any OIDC client that gets a token from Dex like this works:
  - the client ID is the account's Dex client, `acct-<account-id>` (`acct-platform` for global admins). It's a public
    client, so there's no secret, and it has no registered redirect URIs, so Dex accepts only loopback
    (`http://localhost:<port>/...`) or out-of-band redirects for the authorization code flow;
  - the scopes are `openid federated:id groups email`. Without `federated:id`, Dex leaves out the claim that names
    the user's connector, and the control plane rejects the token;
  - alternatively, trade an ID token from the user's upstream identity provider (issued to the connector's client ID,
    with the `profile` scope for its `name` claim) for one from Dex with token exchange, passing the client ID and
    `connector_id`. Dex returns the new token in `access_token`. `scripts/dev-token.sh` does this in the kind
    cluster.
