# Adding a new customer

**Who:** a global admin (a user with an admin claim on the platform account's identity provider).
**Result:** an account for the customer and its first identity provider, so the customer's admins can sign in and
manage the rest themselves.

A customer can't do this alone: until its account has an identity provider, none of its users can authenticate. After
this playbook, its account admins add or change providers through `identity.v1.IdentityService` and issue service
account certificates without you.

An identity provider is a connector in the Dex broker. The control plane creates it, plus the account's Dex client
(`acct-<account-id>`), which allows only that account's connectors. Users sign in through Dex, and the account comes
from the client their token was issued to.

## Before you start

The customer creates an OAuth client for Dex at its identity provider, with **`<auth publicUrl>/auth/callback`** as the
redirect URI (e.g. `https://cp.example.com/auth/callback`; the auth URL is the chart's `controlplane.auth.publicUrl`,
and Dex's issuer is that plus `/auth`). Dex has no ingress of its own, so this is the only public callback. Then get
from them:

| What | Example | Notes |
| --- | --- | --- |
| Company name | `Acme` | For display only; it can change later |
| Issuer URL | `https://acme.okta.com` | Must match the `iss` of their tokens exactly, https, no user info, query, or fragment |
| Client ID and secret | `0oa1b2c3d4`, `...` | The OAuth client above. Send the secret through a secure channel |
| Admin claim | `groups` = `tmprl-owners` | Makes the holder an account admin. Must be `groups`, `email`, or `email_verified` |
| Member restriction | `hd` = `acme.com` | Required for providers anyone can sign in to, such as Google; optional otherwise |

Role claims can only name `groups`, `email`, or `email_verified`, the claims Dex passes through. A `groups` claim needs
the upstream to send `groups` and the connector to set `insecureEnableGroups`, or Dex drops it.

You also need a global admin token (`$TOKEN`), got through the auth listener (see
[Conventions](../README.md#conventions)), and `$CP`, the control plane's URL.

## 1. Create the account

```sh
buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
  -d '{"name": "Acme"}' \
  "$CP/accounts.v1.AccountsService/Create"
```

Note `account.id` from the response (5 lowercase letters and digits, e.g. `k3x9q`). The server assigns it and it never
changes: it ends up in the customer's site certificates. Until step 2, the account has no users.

## 2. Register its identity provider

```sh
buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' -d @- \
  "$CP/identityadmin.v1.IdentityAdminService/CreateProvider" <<'EOF'
{
  "accountId": "k3x9q",
  "spec": {
    "name": "Acme Okta",
    "oidc": {
      "issuer": "https://acme.okta.com",
      "clientId": "0oa1b2c3d4",
      "clientSecret": "...",
      "insecureEnableGroups": true
    },
    "roleClaims": [
      {"name": "groups", "value": "tmprl-owners", "role": "ROLE_ADMIN"}
    ]
  }
}
EOF
```

The request body goes in on stdin (`-d @-`) rather than inline in `-d '{...}'`, which keeps the customer's client secret
out of your shell history and the process listing.

`name` is what Dex's sign-in page shows. The response's `provider.id` is the connector's ID, the account ID plus a
random suffix (e.g. `k3x9q.a8f2kq7m3z`). The client secret is write-only: reads never return it.

`oidc.scopes` is optional. Left empty, Dex requests `openid profile email`. If you set it, include `profile`: Dex's OIDC
connector rejects a sign-in whose upstream ID token has no `name` claim, which most providers only send for `profile`.
Add `groups` if the provider needs it to send that claim.

Who gets in depends on `requireRoleClaim`:

- **Off (the default):** every user the provider signs in is a member; matching claims add roles. Fine for a provider
  only the customer's users can sign in to, like its own Okta org.
- **On:** a user who matches no role claim is rejected. Dex still signs them in, but the control plane refuses the
  token (`Unauthenticated`). Use it whenever the provider serves people outside the customer.

### Google Workspace

Any Google user can sign in to a Google OAuth client, and Google sends no `groups` claim. Build a group from the
Workspace domain claim, `hd`, and require a role claim on it, so personal Google accounts (which have no `hd`) are
rejected:

```json
"spec": {
  "name": "Acme Google",
  "oidc": {
    "issuer": "https://accounts.google.com",
    "clientId": "123-abc.apps.googleusercontent.com",
    "clientSecret": "...",
    "groupsFromClaims": [{"claims": ["hd"], "prefix": "hd", "delimiter": ":"}]
  },
  "requireRoleClaim": true,
  "roleClaims": [
    {"name": "groups", "value": "hd:acme.com", "role": "ROLE_MEMBER"},
    {"name": "email", "value": "alice@acme.com", "role": "ROLE_ADMIN"}
  ]
}
```

`groupsFromClaims` turns `hd` into the group `hd:acme.com`. It works without `insecureEnableGroups`, which only
controls the upstream's own `groups` claim.

Errors:

- `InvalidArgument`: the spec breaks a rule, or the issuer's host doesn't resolve, or resolves to a private address;
  the message says which.
- `NotFound`: no account has that ID.
- `FailedPrecondition`: the account is deleted; undelete it first.

## 3. Check it worked

The control plane picks up the new provider right away on the replica that took the write, and on the others within
`trustReloadInterval` (10 seconds by default). Then ask one of the customer's admins to sign in through `<auth publicUrl>/auth` (see
[Conventions](../README.md#conventions); their client is `acct-k3x9q`) and list their providers with their own token:

```sh
buf curl --protocol grpc -H "Authorization: Bearer $CUSTOMER_TOKEN" --reflect-header '*' \
  -d '{}' "$CP/identity.v1.IdentityService/ListProviders"
```

It should return the provider with `accountId` set to their account. If Dex's sign-in fails, check the redirect URI,
client ID, and secret at their identity provider. `Unauthenticated` from the control plane usually means the token
was issued to another client, was requested without the `federated:id` scope, or (with `requireRoleClaim`) its user
matches no claim.

## 4. Hand over

Send the customer:

- their account ID, and their Dex client ID, `acct-<account-id>`;
- the control plane URL, the data plane URL, and the auth URL (`controlplane.auth.publicUrl`; Dex's issuer is that plus
  `/auth`);
- the next playbook: [deploying the operator and registering a site](../customer/deploying-the-operator.md).

## Offboarding a customer

1. Delete the account:

   ```sh
   buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
     -d '{"id": "k3x9q"}' "$CP/accounts.v1.AccountsService/Delete"
   ```

   This is a soft delete: the control plane drops the account's providers at the next reload, so its users stop
   authenticating. Its connectors and client stay in Dex.
2. Deleting doesn't revoke certificates. To cut off its sites too, add `account k3x9q` to the denylist
   (`denylist.entries` or the ConfigMap `denylist.existingConfigMap` names). Both planes reload it every
   `trustReloadInterval`.

`AccountsService/Undelete` restores a deleted account; remove the denylist entry too if you added one.
