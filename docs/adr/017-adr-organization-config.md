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
2. In the Twake admin panel, an org admin sets a custom OnlyOffice server for their organization.
3. In the Twake dashboard, a cluster admin picks one of the OnlyOffice servers or identity providers already configured for an organization or a context (v2).
4. In the Twake dashboard, a cluster admin sets feature flags for a whole organization or for one instance.

## Decision

- Add an **organization level** between the context and the instance. Configuration then resolves as: code defaults → config file → context → **organization** → instance flags.
- The organization's configuration is **one CouchDB document on the organization instance**. It has the same structure as `cozy.yaml`, with the organization taking the place of the context name: what the file has under `office.<ctx>` goes under `office`, `contexts.<ctx>` under `contexts`, and so on.
- The stack **merges** that document over the member's context when it reads a setting:
  - A block that holds credentials (`office`, later `authentication`) **replaces** the context's block as a whole. An organization's server is never paired with the context's secret.
  - Plain settings (`contexts`) merge key by key; nested maps merge too.
- The config file stays the base and is not reloaded. Process settings (RabbitMQ, CouchDB, Redis, storage, keyrings) have no organization level.
- The stack reads the document through a cache that every write clears, so a change applies to all stack nodes right away.

### What v1 supports

- `office`: the organization's OnlyOffice server (scenarios 1 and 2).
- `contexts.features`: the organization's feature flags (scenario 4). They are a new flag source, after the instance and the manager and before the context: **instance → manager → organization → context (file) → context (CouchDB, with ratios) → defaults**. The manager stays first because a member with `PlanOverridden` has a plan of their own, which the organization must not overwrite.
- Any other section or key is refused when written. A key is added only once its readers resolve settings for an instance instead of a context name.

### Who can change it

- **Cluster admin**: the admin API, `PATCH /instances/organizations/:org_id/config`, can write every supported section. Flags for one instance keep using `PATCH /instances/:domain/feature/flags`.
- **Org admin**: `PATCH /organization/config` on the organization instance, with a token exchange token that has the new `io.cozy.organization.config` scope. It can write only `office`.
- Both admins write the same organization block. It overrides the context's server for this organization only: nothing here changes the context's default. There is no lock, so the last write wins.
- Apps cannot read or write the document: its doctype is blocked in the data API. Secrets are stored encrypted and never returned by the APIs.

### Picking an existing server (v2)

- An organization can point to a server or provider of the file instead of giving its own: `"office": {"use": "<name>"}`, and the same for `authentication`.
- The name is a key of that section in `cozy.yaml`: a context name, or a name added to the file only to be picked. The document then holds no secret.

### Trust

An OnlyOffice server receives every document a member opens with it, and it signs the callbacks the stack uses to save them. Letting an org admin choose the server gives them that access to their members' office documents. We accept this for B2B, where the organization owns its members' data. Because the URL is no longer chosen by ops only, the stack calls organization servers through `safehttp`, so they cannot reach private addresses unless ops trust that network.

### Rollout

- With no organization document, the stack behaves exactly as today.
- Organization documents are written only once every stack node runs a version that reads them. During a rolling deploy, an older node would ignore them, and a member would see the setting flip from one request to the next.

## Consequences

- Organizations get their own OnlyOffice server and flags without a deploy, a restart or a new context.
- Reading the OnlyOffice config, and building the CSP of an HTML page, costs one cached lookup for members of an organization.
- Org admins can choose where their members' office documents are edited.
- Only organizations with an organization instance can have a configuration.
- Each new per-organization setting needs two changes: allow it on write, and make its readers resolve it for an instance.
- The config file, the existing flag sources and their admin routes don't change.

## Not in scope

- Reloading `cozy.yaml` without a restart.
- Settings per instance other than feature flags.
- An organization-level identity provider. Login steps that run before the instance is known look providers up by context or email domain, so they need their own design (v2).
- Checking that an OnlyOffice server answers when it is set. It can be checked later with the server's healthcheck endpoint.

## Open questions

- Security review of the org admin's access to their members' office documents.

Implementation details: [017-organization-config-implementation.md](017-organization-config-implementation.md).
