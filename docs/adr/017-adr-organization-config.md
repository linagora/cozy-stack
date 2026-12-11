# ADR: Organization configuration

## Status

Proposed

## Date

2026-12-11

## Context

B2B organizations need their own settings: their own OnlyOffice server today, their own identity provider later, and feature flags for all their members. The stack has no organization level for any of them.

How the stack is configured today:

| Level | Where | Changed by | Live? |
|---|---|---|---|
| Process | `cozy.yaml` top-level keys (CouchDB, Redis, RabbitMQ, storage, keyrings) | Ops, deploy | No, restart |
| Context | `cozy.yaml` per-context keys: `contexts.<ctx>`, `office.<ctx>`, `authentication.<ctx>`, `mail.contexts.<ctx>`… | Ops, deploy | No, restart |
| Feature flags | Instance doc, manager (`feature_sets`), `contexts.<ctx>.features`, global CouchDB docs for a context and the defaults | Admin API, CLI, Cloudery | Yes |

- The config file is read once at startup. Nothing reloads it.
- A context replaces `contexts.default` as a whole: keys are not merged. Some readers add their own fallback, like `GetSharingConfig`, and they don't all agree.
- OnlyOffice is chosen by context name (`model/office/config.go`). Its URL is also added to the CSP at startup for each context (`web/routing.go`).
- For flags, the first source that has a flag wins. `{orgId}` in a string flag gives each organization its own URL, but there is no way to set a flag for one organization.
- The Cloudery writes the organization's plan (`feature_sets`) on every member that has no plan of its own (`domain.subscription.changed`). The flags of a plan are shared by every organization on that plan.
- An organization exists in the stack only as `org_id` / `org_domain` on its members, plus the organization instance: the instance whose slug is the organization ID ([ADR 009](009-adr-org-drive-provisioning.md)).
- The Twake admin panel already calls the organization instance as an org admin, with a token from `POST /auth/token_exchange` (`org_role` `owner` or `admin`).

Scenarios to support:

1. In the Twake dashboard, a cluster admin sets an OnlyOffice server for one organization.
2. In the Twake admin panel, an org admin sets a custom OnlyOffice server for their organization (v2).
3. In the Twake dashboard, a cluster admin picks one of the OnlyOffice servers or identity providers already configured for an organization or a context (v2).
4. In the Twake dashboard, a cluster admin sets feature flags for a whole organization or for one instance.

## Decision

- Add an **organization level**. A setting is read from the most specific level that has it: the organization, then the context, then the defaults of the file and of the code. Feature flags keep their own order, below.
- The organization's configuration is **one CouchDB document per organization, in the global `secrets` database, with the organization ID as its ID**. Its keys are the sections of `cozy.yaml`, and each value is what the file has for one context: `office.<ctx>` goes under `office`, `mail.contexts.<ctx>` under `mail`, `contexts.<ctx>` under `contexts`. The document has no context name: it applies to every member of the organization, whatever their context.
- A block that holds credentials (`office`, later `authentication`) **replaces** the context's block as a whole. An organization's server is never paired with the context's secret. Plain `contexts` keys, when they are added after v1, merge key by key.
- The config file stays the base and is not reloaded. Process settings (RabbitMQ, CouchDB, Redis, storage, keyrings) have no organization level.
- The stack reads the document through a cache. A write updates the cache, so every stack node sees the change on its next read.

### Sections

Only the sections the file sets per context can have an organization value. The others hold one value for the whole stack process.

Can be set for an organization:

| In the document | In `cozy.yaml` | Holds | When |
|---|---|---|---|
| `office` | `office.<ctx>` | OnlyOffice server and its secrets | v1 |
| `contexts` | `contexts.<ctx>` | Feature flags (`features`), support address, sharing, antivirus, logos… | `features` in v1, other keys when needed |
| `authentication` | `authentication.<ctx>` | OIDC, FranceConnect, token exchange | v2 |
| `registries` | `registries.<ctx>` | App registries | When needed |
| `rag` | `rag.<ctx>` | AI server | When needed |
| `app_accounts` | `app_accounts.<ctx>` | LDAP-REST of the applicative accounts | When needed |
| `common_settings` | `common_settings.<ctx>` | Common settings service | When needed |
| `contacts_search` | `contacts_search.<ctx>` | Calendar autocomplete service | When needed |
| `mail` | `mail.contexts.<ctx>` | SMTP server | When needed |
| `campaign_mail` | `campaign_mail.contexts.<ctx>` | SMTP server for campaign mails | When needed |
| `notifications` | `notifications.contexts.<ctx>` | SMS provider | When needed |
| `fs` | `fs.contexts.<ctx>` | File versioning | When needed |

Set per context, but not for an organization:

| In `cozy.yaml` | Why |
|---|---|
| `clouderies.<ctx>` | The Cloudery of the platform, not of a customer |
| `flagship.contexts.<ctx>` | Certification of the mobile app, the same app for every organization |
| `csp_allowlist.contexts.<ctx>` | It widens what scripts can run. The stack adds the organization's own servers to the CSP itself |

For the whole process, never for an organization:

| In `cozy.yaml` | Holds |
|---|---|
| `host`, `port`, `subdomains`, `admin` | Listening addresses and URL layout |
| `couchdb`, `redis`, `rabbitmq`, `search` | Databases, cache, message broker, OpenSearch |
| `fs` (except `fs.contexts`) | Storage: local, S3 or Swift |
| `vault` | Keys of the stack |
| `jobs`, `konnectors` | Workers and how konnectors run |
| `mail`, `campaign_mail`, `notifications`, `flagship`, `csp_allowlist` (except their `contexts`) | Defaults for every context, mobile app keys, CSP of every page |
| `log`, `geodb`, `remote_assets`, `assets_polling_*`, `move`, `deprecated_apps`, `authorized_hosts_for_confirm_auth`, `password_reset_interval`, `remote_allow_custom_port`, `disable_csp` | Other settings of the process |

### What v1 supports

- `office`: the organization's OnlyOffice server (scenario 1).
- `contexts.features`: the organization's feature flags (scenario 4). They are a new flag source. From the highest priority to the lowest:
  - **instance → organization → manager → context (file) → context (CouchDB, with ratios) → defaults**;
  - for a member with `PlanOverridden`: **instance → manager → organization → …**, so the member keeps their own plan.
  - With the manager first for everyone, the plan written on every member would beat the organization's flags, and a cluster admin could not change a flag of the plan for one organization.
- Any other section or key is refused when written. A key is added only once its readers resolve settings for an instance instead of a context name.

### Who can change it

- In v1, only the **cluster admin**, from the Twake dashboard: the admin API, `PATCH /instances/organizations/:org_id/config`, can write every supported section. Flags for one instance keep using `PATCH /instances/:domain/feature/flags`.
- The organization block overrides the context's value for this organization only: nothing here changes the context's default.
- No app can reach the `secrets` database. Secrets are stored as in the file, like the OAuth secrets of the account types in the same database, and the API never returns them.

### Org admins (v2)

- The Twake admin panel gets `PATCH /organization/config` on the organization instance, with a token exchange token that has a new `io.cozy.organization.config` scope. It writes the document of the organization of that instance, and only `office`.
- Ops turn this route on per context. It is off by default.
- The cluster admin and the org admin write the same organization block. There is no lock, so the last write wins.
- What the org admin gets: the editor's `api.js` is loaded from the OnlyOffice server into the app page, and the server is in the CSP of every app of every member. So whoever runs the server can run JavaScript with the app's token, which reaches all of a member's files, not only the documents opened. The server also signs the callbacks the stack uses to save documents. We accept this for B2B, where the organization owns its members' data.
- The stack calls a server set by an org admin through `safehttp`, so it cannot reach private addresses.
- Before an org admin can switch servers, each editing session keeps the server and the outbox secret it was opened with. Otherwise the edits of the documents open on the old server are lost.

### Picking an existing server (v2)

- A cluster admin can point an organization to a server or provider of the file instead of giving its own: `"office": {"use": "<name>"}`, and the same for `authentication`. Org admins cannot.
- The name is a key of that section in `cozy.yaml`: a context name, or a name added to the file only to be picked. The document then holds no secret.

### Rollout

- With no organization document, the stack behaves exactly as today.
- Organization documents are written only once every stack node runs a version that reads them. During a rolling deploy, an older node would ignore them, and a member would see the setting flip from one request to the next.

## Consequences

- Organizations get their own OnlyOffice server and flags without a deploy, a restart or a new context.
- Reading the OnlyOffice config, and building the CSP of an app page, costs one cached read for members of an organization.
- Changing an organization's server drops the edits of the documents open on the old server, as an ops change of the file does today. v2 removes this before org admins can switch.
- A shared-drive recipient outside the organization cannot open its office documents when the organization has its own server: the editor runs in the recipient's page, whose CSP doesn't allow that server. The same happens today between two contexts with different servers.
- The stack deletes the document with the organization instance. An organization without one keeps its document until the API removes it.
- From v2, org admins can choose where their members' office documents are edited.
- Each new per-organization setting needs two changes: allow it on write, and make its readers resolve it for an instance.
- The config file, the existing flag sources and their admin routes don't change.

## Alternatives considered

- **The document on the organization instance.** A read would need to find the organization instance first. `model/feature` could not import that lookup, which leads back to it. Organizations without an organization instance would get nothing. And the export and move of the organization instance would carry the secrets.
- **A plan per organization in the Cloudery** (`domain.subscription.changed`) for scenario 4. Plans are shared by many organizations, so an exception for one would need a plan of its own, and each change writes every member.
- **Reloading `cozy.yaml`.** Each node reads its own file, and the process settings can't change without a restart.

## Not in scope

- Reloading `cozy.yaml` without a restart.
- Settings per instance other than feature flags.
- An organization-level identity provider. Login steps that run before the instance is known look providers up by context or email domain, so they need their own design (v2).
- Checking that an OnlyOffice server answers when it is set. It can be checked later with the server's healthcheck endpoint.
- The Cloudery writing the organization's plan into the organization document once, instead of its `feature_sets` on every member. The plan and the organization's own flags would stay two parts, as they have two owners.

## Open questions

- Before v2: security review of the org admin's access to their members' files through the OnlyOffice server.

Implementation details: [017-organization-config-implementation.md](017-organization-config-implementation.md).
