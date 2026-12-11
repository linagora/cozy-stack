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
- An organization exists in the stack only as `org_id` / `org_domain` on its members, plus the organization instance: the instance whose slug is the organization ID ([ADR 009](009-adr-org-drive-provisioning.md)).
- The Twake admin panel already calls the organization instance as an org admin, with a token from `POST /auth/token_exchange` (`org_role` `owner` or `admin`).

Scenarios to support:

1. In the Twake dashboard, a cluster admin sets an OnlyOffice server for one organization.
2. In the Twake admin panel, an org admin sets a custom OnlyOffice server for their organization (v2).
3. In the Twake dashboard, a cluster admin picks one of the OnlyOffice servers or identity providers already configured for an organization or a context (v2).
4. In the Twake dashboard, a cluster admin sets feature flags for a whole organization or for one instance.

## Decision

- Add an **organization level** between the context and the instance. Configuration then resolves as: code defaults → config file → context → **organization** → instance flags.
- The organization's configuration is **one CouchDB document on the organization instance**. Its keys are the sections of `cozy.yaml`, and each value is what the file has for one context: `office.<ctx>` goes under `office`, `mail.contexts.<ctx>` under `mail`, `contexts.<ctx>` under `contexts`. The document has no context name: it applies to every member of the organization, whatever their context.
- The stack **merges** that document over the member's context when it reads a setting:
  - A block that holds credentials (`office`, later `authentication`) **replaces** the context's block as a whole. An organization's server is never paired with the context's secret.
  - Plain settings (`contexts`) merge key by key; nested maps merge too.
- The config file stays the base and is not reloaded. Process settings (RabbitMQ, CouchDB, Redis, storage, keyrings) have no organization level.
- The stack reads the document through a cache that every write clears, so a change applies to all stack nodes right away.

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
- `contexts.features`: the organization's feature flags (scenario 4). They are a new flag source, after the instance and the manager and before the context: **instance → manager → organization → context (file) → context (CouchDB, with ratios) → defaults**. The manager stays first because a member with `PlanOverridden` has a plan of their own, which the organization must not overwrite.
- Any other section or key is refused when written. A key is added only once its readers resolve settings for an instance instead of a context name.

### Who can change it

- In v1, only the **cluster admin**, from the Twake dashboard: the admin API, `PATCH /instances/organizations/:org_id/config`, can write every supported section. Flags for one instance keep using `PATCH /instances/:domain/feature/flags`.
- The organization block overrides the context's value for this organization only: nothing here changes the context's default.
- Apps cannot read or write the document: its doctype is blocked in the data API. Secrets are stored encrypted and never returned by the API.

### Org admins (v2)

- The Twake admin panel gets `PATCH /organization/config` on the organization instance, with a token exchange token that has a new `io.cozy.organization.config` scope. It can write only `office`.
- The cluster admin and the org admin write the same organization block. There is no lock, so the last write wins.
- An OnlyOffice server receives every document a member opens with it, and it signs the callbacks the stack uses to save them. Letting an org admin choose the server gives them that access to their members' office documents. We accept this for B2B, where the organization owns its members' data.
- Because the URL is then no longer chosen by ops only, the stack calls organization servers through `safehttp`, so they cannot reach private addresses unless ops trust that network.

### Picking an existing server (v2)

- An organization can point to a server or provider of the file instead of giving its own: `"office": {"use": "<name>"}`, and the same for `authentication`.
- The name is a key of that section in `cozy.yaml`: a context name, or a name added to the file only to be picked. The document then holds no secret.

### Rollout

- With no organization document, the stack behaves exactly as today.
- Organization documents are written only once every stack node runs a version that reads them. During a rolling deploy, an older node would ignore them, and a member would see the setting flip from one request to the next.

## Consequences

- Organizations get their own OnlyOffice server and flags without a deploy, a restart or a new context.
- Reading the OnlyOffice config, and building the CSP of an HTML page, costs one cached lookup for members of an organization.
- From v2, org admins can choose where their members' office documents are edited.
- Only organizations with an organization instance can have a configuration.
- Each new per-organization setting needs two changes: allow it on write, and make its readers resolve it for an instance.
- The config file, the existing flag sources and their admin routes don't change.

## Not in scope

- Reloading `cozy.yaml` without a restart.
- Settings per instance other than feature flags.
- An organization-level identity provider. Login steps that run before the instance is known look providers up by context or email domain, so they need their own design (v2).
- Checking that an OnlyOffice server answers when it is set. It can be checked later with the server's healthcheck endpoint.

## Open questions

- Before v2: security review of the org admin's access to their members' office documents.

Implementation details: [017-organization-config-implementation.md](017-organization-config-implementation.md).
