# Adding a new customer

**Who:** a global admin (a user with the admin claim on the platform account's identity provider).
**Result:** an account for the customer and its first identity provider, so the customer's admins can sign in and
manage the rest themselves.

A customer can't do this alone: until its account has an identity provider, none of its users can authenticate. After
this playbook, its account admins add or change providers through `identity.v1.IdentityService` and issue service
account certificates without you.

## Before you start

Get from the customer:

| What | Example | Notes |
| --- | --- | --- |
| Company name | `Acme` | For display only; it can change later |
| Issuer URL | `https://acme.okta.com` | Must match the `iss` of their tokens exactly, https, no query or fragment |
| Audience | `0oa1b2c3d4` | The OAuth client ID their users sign in with. For Google, the customer creates its own client |
| Admin claim | `groups` = `tmprl-owners` | Makes the holder an account admin |
| Member restriction | `hd` = `acme.com` | Required for shared issuers such as Google; optional otherwise |

You also need a global admin token (`$TOKEN`), and `$CP`, the control plane's URL.

## 1. Create the account

```sh
buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
  -d '{"name": "Acme"}' \
  "$CP/accounts.v1.AccountsService/Create"
```

Note `account.id` from the response (5 lowercase letters and digits, e.g. `k3x9q`). The server assigns it and it never
changes: it ends up in the customer's service account certificates. Until step 2, the account has no users.

## 2. Register its identity provider

```sh
buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
  -d '{
    "accountId": "k3x9q",
    "spec": {
      "issuer": "https://acme.okta.com",
      "audience": "0oa1b2c3d4",
      "roleClaims": [
        {"name": "groups", "value": "tmprl-owners", "role": "ROLE_ADMIN"}
      ]
    }
  }' \
  "$CP/identityadmin.v1.IdentityAdminService/CreateProvider"
```

Who gets in depends on `requireRoleClaim`:

- **Off (the default):** every user with a valid token from that issuer and audience is a member; matching claims add
  roles. Fine for an issuer only the customer's users can sign in to, like its own Okta org.
- **On:** a token that matches no claim is rejected. Use it whenever the issuer serves people outside the customer.
  For Google, set it and add a member claim on the Workspace domain, or every Google user who can use the client ID
  gets in:

  ```json
  "requireRoleClaim": true,
  "roleClaims": [
    {"name": "hd", "value": "acme.com", "role": "ROLE_MEMBER"},
    {"name": "groups", "value": "tmprl-owners", "role": "ROLE_ADMIN"}
  ]
  ```

Errors:

- `AlreadyExists`: another account already registers this issuer and audience. Confirm the client ID with the
  customer.
- `InvalidArgument`: the issuer or claims break a rule; the message says which.

## 3. Check it worked

The control plane loads new providers within `trustReloadInterval` (10 seconds by default). Then ask one of the
customer's admins to list their providers with their own token:

```sh
buf curl --protocol grpc -H "Authorization: Bearer $CUSTOMER_TOKEN" --reflect-header '*' \
  -d '{}' "$CP/identity.v1.IdentityService/ListProviders"
```

It should return the provider with `accountId` set to their account. `Unauthenticated` usually means the token's `iss`
or `aud` doesn't exactly match what you registered, or (with `requireRoleClaim`) it matches no claim.

## 4. Hand over

Send the customer:

- their account ID;
- the control plane URL and the data plane URL;
- the next playbook: [deploying the operator and registering a site](../customer/deploying-the-operator.md).

## Offboarding a customer

1. Delete the account:

   ```sh
   buf curl --protocol grpc -H "Authorization: Bearer $TOKEN" --reflect-header '*' \
     -d '{"id": "k3x9q"}' "$CP/accounts.v1.AccountsService/Delete"
   ```

   This is a soft delete: the account's providers drop out at the next reload, so its users stop authenticating.
2. Deleting doesn't revoke certificates. To cut off its service accounts too, add `account k3x9q` to the denylist
   (`denylist.entries` or the ConfigMap `denylist.existingConfigMap` names). Both planes reload it every
   `trustReloadInterval`.

`AccountsService/Undelete` restores a deleted account; remove the denylist entry too if you added one.
