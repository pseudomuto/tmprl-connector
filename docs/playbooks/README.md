# Playbooks

Step-by-step procedures for running tmprl-connector. Each one says who runs it, what they need first, the steps, and how
to check it worked. They describe the system as it is today; update them in the same change as anything they cover.

## Platform admins

Platform admins run the API servers and hold global admin (an admin role on the `platform` account).

| Playbook                                            | When                                                                       |
| --------------------------------------------------- | -------------------------------------------------------------------------- |
| [Initial deployment](admin/initial-deployment.md)   | Standing up the control plane and data plane for the first time            |
| [Adding a new customer](admin/adding-a-customer.md) | Onboarding a company: creating its account and its first identity provider |

## Customers

Customers are account admins: users whose token carries an admin role claim on their account's identity provider.

| Playbook                                      | When                                                             |
| --------------------------------------------- | ---------------------------------------------------------------- |
| [Deploying the operator and registering a site](customer/deploying-the-operator.md) | Getting a service account certificate and running the operator (partly implemented) |

## Conventions

- Examples use [`buf curl`](https://buf.build/docs/reference/cli/buf/curl/), which the repo already pins. The servers
  serve reflection, so no proto files are needed. Pass `--reflect-header '*'` so reflection requests carry the token.
- `$CP` is the control plane's URL (e.g. `https://cp.example.com:8443`) and `$DP` the data plane's.
- `$TOKEN` is an OIDC ID token from the caller's identity provider. How to get one depends on the provider; nothing in
  this repo signs users in yet.
