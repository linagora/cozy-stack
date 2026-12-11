# Organization configuration: implementation

How to build [ADR 017](017-adr-organization-config.md).

## The document

- In the global `secrets` database (`prefixer.SecretsPrefixer`), in a new doctype `io.cozy.organization.config`, one document per organization, with the organization ID as its ID.
- The organization ID must pass the `safeOrgID` check. That regexp moves from `model/feature` to `model/orgconfig`, which `model/feature` imports.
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
  "_id": "acme",
  "office": {
    "onlyoffice_url": "https://oo.acme.com",
    "onlyoffice_inbox_secret": "inbox",
    "onlyoffice_outbox_secret": "outbox"
  },
  "contexts": {
    "features": { "drive.office.enabled": true }
  }
}
```

- Secrets are stored as in the file, like `client_secret` in the `io.cozy.account_types` documents of the same database.
- `contexts.features` is a map only. The file also accepts a list there; the document does not.

## Reading it

A new package `model/orgconfig`. It imports only `model/instance` and `pkg/*` (`couchdb`, `prefixer`, `cache`, `config`), so `model/feature` and `model/office` can both use it.

```go
// Get returns the document of the organization of the instance. It returns
// an empty Config when the instance has no organization or the organization
// no document.
func Get(inst *instance.Instance) (*Config, error)

// Office returns the OnlyOffice server of the instance: the organization's
// when it has one, else the context's. On an error, it returns the error and
// no server, never the context's.
func Office(inst *instance.Instance) (*config.Office, error)
```

- No `org_id`, or one that fails `safeOrgID`: no organization level, no read.
- Otherwise, one `GetDoc` by organization ID, through `CacheStorage` under `org-config:<org_id>`, for 5 minutes.
- A missing document is cached as `{}`: most organizations have none, and without this every request would reach CouchDB.
- Errors are never cached.
- Readers fill the cache with `SetNX`. A write `Set`s the new document after it is saved. So a reader that read the old document before the write cannot put it back after the write.
- On an error:
  - `Office` returns no server, so opening a document fails and a callback is refused. Members are never sent to a server the organization didn't choose.
  - `GetFlags` logs it and skips the organization source, as it does for the manager. `EnabledStrict` and `EnabledFresh` return it.
- `instance.SettingsContext()` cannot call `orgconfig`, which imports `instance`. The first plain `contexts` key added after v1 needs a function of `orgconfig` that merges the organization's `contexts` over `SettingsContext()`, and its readers move to it.

## Merge rules

| Section | Rule |
|---|---|
| `office` | Replaces the context's `office` block as a whole |
| `contexts.features` | Each flag is a key of the organization flag source |
| other `contexts` keys (later) | Merged key by key over `SettingsContext()`; maps merge, lists and values replace |
| `authentication` (v2) | Replaces the context's block as a whole |

## Readers to change

- `model/office/config.go`: `GetConfig(contextName)` becomes `GetConfig(inst)`, returns an error too, and calls `orgconfig.Office`. Its callers:
  - `model/office/callback.go`: checks the callback signature with the outbox secret.
  - `model/office/force_save.go`: `SaveOpenSession` runs on every download. It checks `IsOfficeDocument` and the session key first, and reads the config only for an open office document, so other downloads cost what they cost today.
  - `model/sharing/open_office.go`: the instance that holds the file, as today.
- CSP:
  - `web/routing.go` keeps adding the servers of the file's contexts at startup.
  - The organization's server is added with `middlewares.AppendCSPRule` in `web/apps/serve.go`, after the early return for assets, as `allowExternalIntentServicesFrame` does. Only app pages pay the read, not every JS, CSS or image request.
  - Only `scheme://host[:port]` of the URL goes in `script-src` and `frame-src`.
- Flags, `model/feature/flag.go`:
  - `addOrganization` runs before `addManager` in `GetFlags`, or after it when `inst.PlanOverridden`. The same in `resolveEnabled`.
  - Its source ID is `io.cozy.settings.flags.organization` (new const), so `GET /settings/flags?include=source` shows it.
  - `{orgId}` replacement applies to its values like to the others.
- `lifecycle.Destroy` deletes the document when it destroys an organization instance (`IsOrganizationInstance`).

## Cluster admin API

On the admin port, next to the other `/instances` routes.

### GET /instances/organizations/:org_id/config

Returns the document without its secrets, as `GET /instances/contexts/:name` leaves out `client_secret`.

```http
GET /instances/organizations/acme/config HTTP/1.1
```

```json
{
  "office": { "onlyoffice_url": "https://oo.acme.com" },
  "contexts": { "features": { "drive.office.enabled": true } }
}
```

### PATCH /instances/organizations/:org_id/config

A JSON merge patch (RFC 7396) of the document: a key set to `null` is removed, and the organization goes back to the context's value.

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

Rules for `office`:

- `"office": null` removes the block: the organization goes back to the context's server.
- The URL must parse, use `https`, and have no userinfo, query or fragment. A trailing `/` is removed, as `makeOffice` does.
- A new URL needs both secrets in the same patch, so a server never keeps the secrets of the previous one.
- Without a new URL, a secret left out keeps its stored value.
- A block must keep a URL and an outbox secret (`Office.Check`). A block without a URL is refused, as it would leave the organization with no server.

Answers:

- `200 OK` with the new document, without its secrets.
- `400 Bad Request` for an invalid organization ID, a section or key that is not supported, or an `office` block that breaks the rules above.
- `404 Not Found` when no instance has this organization ID (`instance.ListByOrgID`), so a typo doesn't create a document.

On a CouchDB conflict, the stack reads the document again and applies the patch again: a merge patch doesn't depend on the revision it was written for. So the last write wins, and clients need no retry.

Each write logs, in the `org-config` namespace, the organization ID, who wrote it, and the names of the keys changed. Values are not logged.

Flags for one instance keep using `PATCH /instances/:domain/feature/flags`.

## Org admin API (v2)

On the organization instance, for the Twake admin panel. Not in v1.

- A context setting turns the route on. It is off by default.
- `io.cozy.organization.config` is added to `tokenExchangeAllowedScopes` (`web/auth/token_exchange.go`).
- `GET /organization/config` and `PATCH /organization/config` behave as the admin routes, with these differences:
  - They need a permission on the whole `io.cozy.organization.config` doctype (`middlewares.AllowWholeType`).
  - They answer `403 Forbidden` when the instance is not an organization instance (`IsOrganizationInstance`), and use its `org_id`.
  - They read and write only `office`, without `use`. Any other key answers `403 Forbidden`.
  - Each secret must have at least 32 characters: the outbox secret is what protects the callbacks.
- The `office` block records that an org admin wrote it. One helper in `model/office` picks the HTTP client for both calls to the server: the download of the saved file (`callback.go`) and the force-save command (`force_save.go`).
  - A server set by an org admin goes through `safehttp`. `safehttp.DefaultClient` times out after 10 s, against 60 s today, and allows only ports 80 and 443. The helper keeps the 60 s.
  - A server set by the cluster admin keeps `docserverClient`, so a private server needs no `SetTrustedPrivateNetworks`, which would open that network to every `safehttp` caller.
- The office store keeps, for each session, the server URL and outbox secret it was opened with. The callback check and the force-save command use them, so switching servers doesn't lose the edits of open documents.

## Tests

- Merge: no document, `office` only, flags only, a `null` removing a key.
- Office rules: a new URL without secrets, `"office": null`, a block without a URL, a secret left out with the same URL, a URL with a query, userinfo or a `;`.
- Flags order: the same flag set on the instance, the organization and the manager, for a member with and without `PlanOverridden`; `{orgId}` in an organization value.
- Office: a member gets the organization's server and secret; a member of another organization and a member with no organization get the context's; a read error gives no server.
- Cache: a write updates the key; a missing document is cached; an error is not; a reader that read before a write doesn't put the old document back.
- Downloads: a download of a file that is not an office document doesn't read the organization config.
- API: unsupported section, unknown organization, secrets never returned, a conflict applied again.
- CSP: the organization's server is in `script-src` and `frame-src` of app pages, as `scheme://host`, for its members only.
- v2, org admin API: a token on a member instance, an org admin writing `contexts` or `use`, a short secret, a server that redirects to a private address (refused on both calls), a callback signed by the old server after a switch.

## Pull requests

1. Optional, independent: cache the context and default flag documents. Today `GetFlags` reads both from CouchDB on every call, up to three times when serving an app page.
2. `model/orgconfig`, the doctype, the cluster admin API, the organization flag source, the office readers and CSP, and the deletion with the organization instance.
3. v2: the org admin API, the token exchange scope, the HTTP client helper, and the server of each session in the office store.
4. v2: `"use": "<name>"`, resolved against the keys of the file's `office` (or `authentication`) section, and an organization-level identity provider. An `office` key that is no context still gets its server in the startup CSP, which is harmless. An `authentication` key that is no context must not be matched by `GetOIDCContextByDomain`: to check in the v2 design.

The dashboard starts writing documents only once every stack node runs PR 2, and the admin panel once they run PR 3. An older stack answers `404` on these routes, so a client can hide the feature until then.
