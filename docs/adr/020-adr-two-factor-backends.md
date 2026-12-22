# ADR: One two-factor API with a local and a directory backend

## Status

Proposed

## Date

2026-12-22

## Context

The stack has two kinds of two-factor authentication (2FA), stored in the `auth_mode` of the instance:

- `two_factor_mail`: the stack does everything. It emails a code to the instance's address and asks for it at login. This works without any other service.
- `two_factor_oidc`: the identity provider asks for the code. The stack only keeps a copy of the status to display it. The user turns 2FA on or off in a separate sign-up application, which tells the stack through RabbitMQ (`user.2fa.updated` and `user.recovery-email.updated`).

This causes three problems:

1. Settings only supports the second kind. [Its 2FA section](https://github.com/linagora/cozy-settings/blob/f930f98dce022addec100039c57e1b4974ffdec7/src/components/2FA/index.jsx) reads `two_factor_oidc` and links to the sign-up application. A user of a standalone stack cannot turn 2FA on there.
2. The copy can be wrong. It needs a queue in every environment and a backfill for users who enabled 2FA before the queue existed.
3. Settings depends on the deployment: it needs the `signup.url` and `settings.2fa.url` flags to know where to send the user.

The stack can now call LDAP-REST for the owner of an instance ([ADR 011](011-adr-applicative-accounts-proxy.md)), so it can read and change the 2FA status at its source. The stack must still work alone, without LDAP-REST or an identity provider.

## Decision

- Settings uses one 2FA API on the stack. It is the same for every deployment, and Settings does not know which backend answers.
- The stack has two backends, chosen per context:
  - The local backend uses the existing `two_factor_mail` login. It is the default when the user logs in with the Cozy password, and needs no new configuration.
  - The directory backend reads and writes the 2FA status and the recovery email in LDAP, through LDAP-REST. The identity provider reads them there and asks for the code at login.
- 2FA is unavailable in Settings when the context sets `disable_password_authentication` without the directory backend. The identity provider handles the login there, and a second code from the stack would only add to it.
- 2FA is also unavailable on organization instances, which do not belong to a single user.
- With the local backend, 2FA is unavailable in Settings for an instance that logs in with a magic link or FranceConnect. Its owner has no Cozy password to confirm their identity with. An instance that already has `two_factor_mail` keeps it.
- The stack keeps no copy of the directory's values. A change made elsewhere shows the next time Settings is opened.
- Only one side asks for the code at login: the stack with the local backend, the identity provider with the directory backend. With the directory backend, the stack refuses to set `two_factor_mail`.
- The directory backend requires `disable_password_authentication` on the context. On such a context the stack refuses every login that does not go through the identity provider: the Cozy password, including the one set for the password manager, and magic links. Any other login would skip the identity provider's 2FA.
- The stack never calls the identity provider to manage 2FA. The two only share the LDAP entry.

```mermaid
flowchart LR
  Settings -->|2FA API| Stack[cozy-stack]
  Stack -->|local| Instance[(Instance document)]
  Stack -->|directory| Rest[LDAP-REST]
  Rest --> LDAP[(LDAP)]
  IdP[Identity provider] -->|reads at login| LDAP
```

### API

The routes accept the Settings app only.

- `GET /settings/two-factor` returns the status, the address that receives the codes, and whether the user can change that address. When `available` is `false`, it is the only field and Settings hides the section.

  ```json
  { "available": true, "enabled": true, "email": "alice@example.org", "email_editable": true }
  ```

- `POST /settings/two-factor/code` emails a code to the address, to prove that the user can read it. It uses up the `confirmation` (see below) and keeps the address as a pending change.

  ```json
  { "email": "alice@example.org", "confirmation": "543d7eb8149c" }
  ```

- `PUT /settings/two-factor` with the code applies the pending address and the status:

  ```json
  { "enabled": true, "code": "123456" }
  ```

- `PUT /settings/two-factor` with a `confirmation` turns 2FA off. No emailed code is needed:

  ```json
  { "enabled": false, "confirmation": "543d7eb8149c" }
  ```

With the local backend, the address is always the instance's email and `email_editable` is `false`. With the directory backend, it is the recovery email.

The emailed code is the same for both backends:

- It is random, works once, and expires after 15 minutes with the pending change.
- Five wrong codes cancel the pending change. They do not count as failed logins, which can block the instance.
- While a change is pending, the user can ask for a new code for the same address without confirming again. The new code replaces the old one, and sending is rate limited per instance and per address.
- The pending change belongs to the session that created it. Another session cannot apply it.
- The stack stores a hash of the code, and logs neither the code nor the address.

The current code that validates the instance's email does not fit: it is the same for several minutes, can be reused, and its wrong attempts are not counted.

### Identity confirmation

An open session is not enough to change 2FA: someone using it could turn 2FA off, or lock the owner out with another address. The `confirmation` is the code that `/auth/confirm` gives after the user proves their identity again.

`/auth/confirm` already asks for the Cozy password, or goes through the identity provider when the context disables passwords. It needs these changes:

- With the identity provider, the stack asks for a new login (`prompt=login`). The 2FA routes only accept a confirmation that comes from the authorization code flow, with an `auth_time` in the ID token that shows a recent login. An `id_token` or `access_token` passed in the URL can open a session, but cannot confirm an identity for 2FA.
- The 2FA routes use up the confirmation. Today it can be reused for 5 minutes.
- A confirmation is asked for 2FA and tied to the session that asked. The 2FA routes refuse one made for another purpose or by another session.
- With the directory backend, the email in the ID token must be the instance's email, which is the user the stack names to LDAP-REST. Otherwise an instance with a wrong email would change another user's 2FA.

The identity provider must ask for the second factor again on a forced login. Otherwise someone with the password and an open session could turn 2FA off. The stack can only check `auth_time`: when the identity provider hands the login to another one, that one must ask again too. Each deployment checks both before it uses the directory backend.

A provider may skip the new login when the last one was only moments ago, so `auth_time` can be up to one minute older than the request for confirmation. Without `auth_time`, the confirmation is refused.

With the local backend, the confirmation asks for the Cozy password, then for a code when 2FA is on. Changing the instance's email asks for the same confirmation, since that address receives the codes.

```mermaid
sequenceDiagram
  participant U as Settings
  participant S as cozy-stack
  participant I as Identity provider
  participant L as LDAP-REST
  U->>S: /auth/confirm
  S->>I: login with prompt=login
  I-->>S: ID token with auth_time
  S-->>U: confirmation
  U->>S: POST /settings/two-factor/code {email, confirmation}
  S-->>U: code sent by email
  U->>S: PUT /settings/two-factor {enabled, code}
  S->>L: write the status and the recovery email
  L-->>S: OK
  S-->>U: 204 No Content
```

With the local backend, the user confirms with their Cozy password and the stack updates `auth_mode` instead of calling LDAP-REST.

### What the user is told

- Every change sends an email to the instance's address. When the recovery email changes, the old one gets it too, so that the owner sees a change they did not make. The email has no link to click, so that a fake one is easier to spot.
- Turning 2FA on only affects new logins. Open sessions, trusted browsers, connected devices and applicative accounts keep working. Settings says so, and links to the pages where the user can revoke devices and applicative accounts.

### Configuration

The backend is set on the context. The directory backend uses the LDAP-REST URL and credentials already set in `app_accounts`:

```yaml
contexts:
  my-context:
    two_factor_backend: directory

authentication:
  my-context:
    disable_password_authentication: true

app_accounts:
  my-context:
    url: https://ldap-rest.example.org
    service_id: cozy-stack
    secret: a-secret-of-at-least-32-characters
```

Having `app_accounts` does not select the directory backend, since a deployment can use applicative accounts alone.

### What the stack needs from LDAP-REST

- Read and write the 2FA status and the recovery email of a user found by email, as the applicative accounts routes do. The stack knows neither the user's ID in LDAP nor their organization's.
- Write both values in one operation.
- Refuse to leave 2FA on without a recovery email, whoever makes the change. The identity provider has nowhere to send the code, and the user cannot log in.
- Refuse a recovery email that is one of the user's own addresses or aliases, since they may need to log in to read it, or that belongs to another user. The error must let Settings explain the reason.
- Limit the stack's credential to these two fields and to the applicative accounts. The limit must be in place before a context uses the directory backend.
- Log each change with the service that made it.

## Failure cases

- LDAP-REST is down or refuses the stack's credential: the routes answer `502 Bad Gateway` and Settings shows an error. The stack never falls back to the local backend and never reports 2FA as off.
- LDAP-REST finds no user, or several, for the instance's email: the routes answer `409 Conflict` and the stack logs it. Settings asks the user to contact support.
- LDAP-REST refuses the address: the `PUT` answers `422 Unprocessable Entity` with the reason, and nothing changes.
- `two_factor_backend: directory` without a complete `app_accounts`, or without `disable_password_authentication`: the stack logs an error and the 2FA routes answer `502 Bad Gateway`.
- LDAP-REST times out on a write: the change may have been made. Settings reads the status again instead of assuming that it failed.
- The user no longer has access to the address that receives the codes: they cannot log in, so they cannot fix it in Settings. Support turns 2FA off after checking who they are, in the directory or with the `auth_mode` of the instance. Users without an organization have no administrator to ask, so the deployment needs this procedure before it enables 2FA.
- An instance moves from a directory context to a local one: its 2FA status stays in the directory, and the user has to turn 2FA on again.

## Migration

1. Ship the routes in the stack. In the same release, `PUT /settings/instance/auth_mode` stops turning 2FA off, since only the new routes confirm the user's identity, and stops turning it on where the local backend does not apply.
2. In each environment, deploy the LDAP-REST routes and the credentials, then set `two_factor_backend: directory` on the contexts where the identity provider handles 2FA. An instance still in `two_factor_mail` there keeps it until 2FA is on in the directory for its owner, then goes back to `basic`. The user may get two codes in between, but never loses 2FA.
3. Release Settings with the new API, without the `signup.url` and `settings.2fa.url` flags for 2FA.
4. Remove the `user.2fa.updated` and `user.recovery-email.updated` queues from the stack's configuration and delete them on the brokers. Other services still publish these events, so a queue left without a consumer would keep filling up.
5. Remove the two consumers, `two_factor_oidc` and `PUT /settings/instance/auth_mode` from the stack. Delete the `recovery_email` copy from the settings documents, where any app that reads the settings can see it.

Until step 4, going back means releasing the previous Settings. No backfill is needed, since the directory already has the values.

## Alternatives considered

- Keep the copy fed by RabbitMQ. Settings stays able to show the status when LDAP-REST is down, but the copy needs a queue per environment and a backfill, it can be wrong, and it does nothing for standalone stacks.
- Let Settings choose between the stack and LDAP-REST. Each client would then have to know how the deployment works, and the mobile and desktop apps would repeat that logic.
- Use the 2FA of the stack everywhere. It only protects the login to the stack, not the other apps behind the identity provider.
- Give recovery codes to users who lose access to their address. With the directory backend, the identity provider would have to support them too. They can be added later.
- Close every session and revoke every device when 2FA is turned on. The stack cannot do it for the other apps behind the identity provider, so it would promise more than it does.

## Consequences

- Standalone users can turn 2FA on in Settings, with no extra service.
- Users of a directory can manage 2FA without leaving Settings.
- Another way to store 2FA can be added as a backend, without changing Settings.
- With the directory backend, the 2FA section of Settings needs LDAP-REST to be up. Login does not: the identity provider reads LDAP directly.
- The stack's LDAP-REST secret becomes more sensitive. It can turn 2FA off for any user, and where the recovery email also resets passwords, changing that email can be enough to take over an account.
- Where the recovery email also resets passwords, 2FA protects less: one mailbox can give both the new password and the code.
- On contexts that disable password login, the password set for the password manager no longer opens a session. The password manager's own API still accepts it, and the directory's 2FA does not cover that, as with `two_factor_oidc` today.
- A script running in Settings can still change 2FA during a confirmation that the user makes themselves. The confirmation protects against a stolen session, not against a compromised Settings app.
- From step 1 of the migration, a client that turns 2FA off through `PUT /settings/instance/auth_mode` gets an error and has to use the new routes.
