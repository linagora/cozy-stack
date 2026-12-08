# ADR: Applicative accounts through a stack proxy to LDAP-REST

## Status

Accepted

## Date

2026-12-01

## Context

Applicative accounts give a user one password per app or device, for the clients that sync mail, calendars and contacts over IMAP, SMTP, CalDAV and CardDAV. They live in LDAP, since IMAP authenticates with a bind on it, and LDAP-REST manages them (list, create, delete).

The Settings app manages them, in SaaS and on-prem alike. LDAP-REST needs a server credential and does no per-caller authorization, so the browser cannot call it: something must check who the caller is and limit the call to their own accounts.

The [discussion](https://github.com/linagora/cozy-settings/issues/925) compared a dedicated SSO proxy, a backend like the Admin Panel's, and a stack route. Settings is already authenticated against the stack, and the stack reads the applicative accounts anyway for WebDAV, so the stack route adds no service and no dependency.

The stack's remote doctypes, which already proxy external APIs, do not fit: they support one auth mode, which LDAP-REST does not accept, cannot put the user's email in the URL, and keep one secret per doctype with no per-context configuration. Their generic endpoint also raised security issues, and it would make the client know the LDAP-REST API.

## Decision

- The stack exposes three routes that forward to the LDAP-REST app-accounts API:
  - `GET /settings/app-accounts` lists the accounts (`uid`, `name`).
  - `POST /settings/app-accounts` with `{ "name": "..." }` creates one, and returns its `uid`, `mail` and `pwd`. The password is returned this once only.
  - `DELETE /settings/app-accounts/:uid` revokes one.
- On each call to these three routes, the stack:
  1. accepts the Settings app only (`middlewares.RequireSettingsApp`);
  2. checks the `settings.applicative-accounts.enabled` flag (`feature.Enabled`, `feature.EnabledFresh` on creation), and answers `403 Forbidden` without it;
  3. sets the LDAP-REST `:user` to the instance owner's email (`SettingsEMail`), never to a value from the request, so a user only reaches their own accounts;
  4. signs the call with its LDAP-REST credential, which never reaches the browser;
  5. returns the LDAP-REST status and body as is.
- Two more routes set up an account on an iPhone or iPad, without LDAP-REST (added on 2026-12-08, [linagora/cozy-settings#935](https://github.com/linagora/cozy-settings/issues/935)):
  - `POST /settings/app-accounts/mobileconfig` with `{ "uid", "name", "password" }`, for the Settings app, returns a link valid for 8 minutes. The link holds a random token, under which the stack cache (Redis in production) keeps the account for this instance for 8 minutes.
  - `GET /settings/app-accounts/mobileconfig/:token`, public since the phone is not signed in, returns an unsigned `.mobileconfig` profile with the password, built from the servers flag below. No device detection and no HTML page; Android is left to Settings.
- No doctype: the stack stores nothing about applicative accounts in CouchDB, only the account of a profile link in its cache for 8 minutes, and the routes do not use the JSON:API format. Settings calls them with `fetchJSON`.
- Each deployment sets the server settings shown to the user (host, port and security for IMAP and SMTP, a URL for CalDAV and CardDAV) in the `settings.applicative-accounts.servers` flag of its context features. The stack reads it only to build the iOS profile.

### Flow

```mermaid
sequenceDiagram
  participant U as Settings app
  participant S as cozy-stack
  participant L as LDAP-REST
  U->>S: POST /settings/app-accounts {name}
  S->>S: Settings app token? flag enabled?
  S->>L: POST /api/v1/users/:email/app-accounts {name}, signed
  L-->>S: {uid, pwd, mail}
  S-->>U: {uid, pwd, mail}
```

### Server-to-server authentication

The stack signs each call to LDAP-REST with HMAC-SHA256, through the LDAP-REST `core/auth/hmac` plugin, as the Admin Panel backend, the registration service and the cloudery already do:

- The stack and LDAP-REST share a secret, declared on the LDAP-REST side under a service id for the stack: `--auth-hmac "cozy-stack:<secret>:Cozy Stack"`.
- For each call, the stack computes `HMAC-SHA256(secret, "METHOD|PATH|timestamp|body-hash")`, where `timestamp` is in milliseconds and `body-hash` is the SHA-256 of the JSON body (empty for `GET` and `DELETE`), and sends `Authorization: HMAC-SHA256 cozy-stack:<timestamp>:<signature>`.
- LDAP-REST recomputes the signature and refuses a timestamp outside its window (2 minutes by default), so a captured request cannot be replayed later.
- The `core/auth/authzPerRoute` plugin limits the stack's service to the app-accounts routes, so a leaked secret gives no access to the rest of the directory:

  ```
  --authz-per-route "Cozy Stack:GET:/api/v1/users/*/app-accounts"
  --authz-per-route "Cozy Stack:POST:/api/v1/users/*/app-accounts"
  --authz-per-route "Cozy Stack:DELETE:/api/v1/users/*/app-accounts/*"
  ```

The secret stays in the stack configuration and is never sent to the browser. The user is authenticated by the stack only (step 1 above): LDAP-REST trusts the stack for who the user is, and the `:user` the stack sets.

### Configuration

The LDAP-REST URL, the service id and the secret are set per context in the stack configuration, like `common_settings` or `contacts_search`. A context without them answers the routes with an error, whatever the flag.

## Consequences

- No new service: the routes ship with the stack, on the web and in the mobile and desktop apps.
- Who gets the feature is a flag: the paid plans set it in SaaS, the context features on-prem.
- A user who loses access to the feature keeps the accounts already created, which keep working.
- The email is a safe `:user`: in SaaS it is generated from the domain, on-prem it comes from the external identity provider.
- LDAP-REST gets one more entry point next to the Admin Panel backend, and each new app-accounts operation (e.g. editing an account) needs a new stack route. A dedicated proxy in front of LDAP-REST, such as `ldap-rest-sso-proxy`, may replace these routes later.

## Open questions

- LDAP-REST lists only `uid` and `name`, while Settings shows the creation date of each account. LDAP-REST needs to return it.
- Settings asks the user to confirm their identity before creating an account. The stack's `/auth/confirm` checks the Cozy passphrase, which users signed in through OIDC may not have, and LDAP-REST has no password check. Options: a bind check in LDAP-REST, or an OIDC re-authentication.
- LDAP-REST caps accounts at 5 by default and has no "no limit" value, while the product wants no limit.
