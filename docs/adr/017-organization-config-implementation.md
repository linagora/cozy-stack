# Organization configuration: implementation

How to build [ADR 017](017-adr-organization-config.md).

## The document

- On the organization instance, in a new doctype `io.cozy.organization.config`, one document with the ID `config`.
- The doctype is added to the data API blocklist as `none` (`model/permission/doctype.go`), so no app can read or write it through `/data`.
- Rule: what `cozy.yaml` has under `<section>.<context>` or `<section>.contexts.<context>` goes under `<section>` in the document. The sections are listed in the ADR.

The same settings in the file, for a context, and in the document, for an organization:

```yaml
office:
  acme:
    onlyoffice_url: https://oo.acme.com
    onlyoffice_inbox_secret: inbox
    onlyoffice_outbox_secret: outbox
contexts:
  acme:
    features:
      drive.office.enabled: true
```

```json
{
  "_id": "config",
  "office": {
    "onlyoffice_url": "https://oo.acme.com",
    "onlyoffice_inbox_secret": "<encrypted>",
    "onlyoffice_outbox_secret": "<encrypted>"
  },
  "contexts": {
    "features": { "drive.office.enabled": true }
  }
}
```

- Secret values are encrypted with `account.EncryptCredentialsData` (the stack's credentials key, as for account passwords) and decrypted when they are used.
- `contexts.features` is a map only. The file also accepts a list there; the document does not.

## Finding the document of an instance

- No `org_id`, or one that fails the `safeOrgID` check of `model/feature/flag.go`: no organization level.
- Otherwise, the organization instance is found as `findOrgInstance` does in `model/sharing/member.go`: first `<org_id>.<parent domain of the member>`, then the instances of the organization. That function moves to `model/orgdirectory` so both callers share it.
- The document is cached in `CacheStorage` under `org-config:<org_id>`, for 5 minutes. A missing organization instance or document is cached too, as `{}`: most organizations have no document, and without this every request would reach CouchDB.
- Every write through the APIs clears the key. With Redis behind `CacheStorage`, all stack nodes see the change on their next read. The TTL only matters for a document edited directly in CouchDB.

A new package `model/orgconfig`:

```go
// Get returns the organization document of the instance, from the cache.
// It returns an empty Config when the instance has no organization level.
func Get(inst *instance.Instance) (*Config, error)

// Office returns the OnlyOffice server of the instance: the organization's
// when it has one, else the context's.
func Office(inst *instance.Instance) *config.Office
```

## Merge rules

| Section | Rule |
|---|---|
| `office` | Replaces the context's `office` block as a whole |
| `contexts.features` | Each flag is a key of the organization flag source |
| other `contexts` keys (later) | Merged key by key over `SettingsContext()`; maps merge, lists and values replace |
| `authentication` (v2) | Replaces the context's block as a whole |

In v1, `SettingsContext()` does not change: only `features` is read from `contexts`. The first plain `contexts` key added later will make `SettingsContext()` merge the organization's `contexts`. It already takes an instance, so its callers don't change. Readers that take a context name (`GetSharingConfig`, `GetOIDC`…) must move to an instance first.

## Readers to change

- `model/office/config.go`: `GetConfig(contextName)` becomes `GetConfig(inst)` and calls `orgconfig.Office(inst)`. Its callers:
  - `model/office/callback.go`: checks the callback signature with the outbox secret.
  - `model/office/force_save.go`.
  - `model/sharing/open_office.go`: the instance that holds the file, as today.
- v2, with the org admin API: `model/office/callback.go` downloads the saved file with the `safehttp` client instead of `docserverClient` when the server comes from an organization. Ops can still allow private networks with `SetTrustedPrivateNetworks`.
- CSP: `web/routing.go` keeps adding the servers of the file's contexts at startup. `web/middlewares/secure.go` adds the organization's server to `script-src` and `frame-src` for each request, next to the existing `org_id` / `org_domain` entries.
- Flags, `model/feature/flag.go`:
  - `addOrganization` runs after `addManager` in `GetFlags`, and at the same place in `resolveEnabled`.
  - Its source ID is `io.cozy.settings.flags.organization` (new const), so `GET /settings/flags?include=source` shows it.
  - `{orgId}` replacement applies to its values like to the others.

## Cluster admin API

On the admin port, next to the other `/instances` routes.

### GET /instances/organizations/:org_id/config

Returns the document. Each secret that is set is shown as `"***"`.

```http
GET /instances/organizations/acme/config HTTP/1.1
```

```json
{
  "office": {
    "onlyoffice_url": "https://oo.acme.com",
    "onlyoffice_inbox_secret": "***",
    "onlyoffice_outbox_secret": "***"
  },
  "contexts": { "features": { "drive.office.enabled": true } }
}
```

### PATCH /instances/organizations/:org_id/config

A JSON merge patch (RFC 7396) of the document: a key set to `null` is removed, and the organization goes back to the context's value. A secret left out keeps its stored value.

```http
PATCH /instances/organizations/acme/config HTTP/1.1
Content-Type: application/json

{
  "office": {
    "onlyoffice_url": "https://oo.acme.com",
    "onlyoffice_inbox_secret": "inbox",
    "onlyoffice_outbox_secret": "outbox"
  },
  "contexts": { "features": { "drive.office.enabled": true, "old.flag": null } }
}
```

Answers:

- `200 OK` with the new document, secrets masked.
- `400 Bad Request` for a section or key that is not supported, a server URL that is not `https`, or an `office` block that fails `Office.Check` (URL without outbox secret).
- `404 Not Found` when the organization has no organization instance.
- `409 Conflict` when the document changed during the write. The client retries.

Each write logs, in the `org-config` namespace, the organization ID, who wrote it, and the names of the keys changed. Values are not logged.

Flags for one instance keep using `PATCH /instances/:domain/feature/flags`.

## Org admin API (v2)

On the organization instance, for the Twake admin panel. Not in v1.

- `io.cozy.organization.config` is added to `tokenExchangeAllowedScopes` (`web/auth/token_exchange.go`).
- `GET /organization/config` and `PATCH /organization/config` behave as the admin routes, with three differences:
  - They need a permission on the whole `io.cozy.organization.config` doctype (`middlewares.AllowWholeType`).
  - They answer `403 Forbidden` when the instance is not an organization instance (`IsOrganizationInstance`).
  - They read and write only `office`. Any other section answers `403 Forbidden`.

## Tests

- Merge: no document, `office` only, flags only, a `null` removing a key, a secret left out.
- Flags order: instance, manager and organization values for the same flag; `{orgId}` in an organization value.
- Office: a member gets the organization's server and secret; a member of another organization and a member with no organization get the context's.
- Cache: a write clears the key; a missing document is cached.
- API: unsupported section, `http` URL, missing secret, secrets never returned.
- v2, org admin API: a token on a member instance, an org admin writing `contexts`.
- CSP: the organization's server is in `script-src` and `frame-src` for its members only.

## Pull requests

1. Optional, independent: cache the context and default flag documents. Today `GetFlags` reads both from CouchDB on every call, up to three times when serving an app page.
2. `model/orgconfig`, the doctype, the cluster admin API, the organization flag source, and the office readers and CSP.
3. v2: the org admin API, the token exchange scope and `safehttp` for organization servers.
4. v2: `"use": "<name>"`, resolved against the keys of the file's `office` (or `authentication`) section, and an organization-level identity provider. An `office` key that is no context still gets its server in the startup CSP, which is harmless. An `authentication` key that is no context must not be matched by `GetOIDCContextByDomain`: to check in the v2 design.

The dashboard starts writing documents only once every stack node runs PR 2, and the admin panel once they run PR 3. An older stack answers `404` on these routes, so a client can hide the feature until then.
