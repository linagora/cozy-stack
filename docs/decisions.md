# Decisions

Decisions taken on cozy-stack, oldest first. Append only: a decision that changes gets a new entry that replaces the old one and cites it. Entry format: the `twake-decisions` skill of [linagora/twake-guidelines](https://github.com/linagora/twake-guidelines/blob/main/skills/twake-decisions/SKILL.md).

Categories: UX, UI, Product, Architecture, Infra, Tech.

## 2026-11-24, [Tech] Shared roots are found through the referenced-by view

- Decision: the access resolver finds the shared roots above a document by reading the `referenced-by` view for `io.cozy.sharings` and keeping the directories at the ancestor paths, not with a Mango `$in` on `dir-by-path`.
- Decided by: agent ([#5382](https://github.com/linagora/cozy-stack/issues/5382)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: CouchDB cannot use `$in` as an index range, so the Mango query read every directory on each move and access check ([#5380](https://github.com/linagora/cozy-stack/issues/5380)).
- Scope: `model/sharing` (`AccessResolver`), used by file moves, shared drives, opening files, drive activity and recents.

## 2026-11-25, [Tech] Search keys join the domain and the doc id with a colon

- Decision: `Key` is `<domain>:<doc id>`, as in ADR 008, although a domain with a port and a doc id with a colon could give the same key.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5259#discussion_r4682719679)
- Why: a domain only has a colon with a port, which happens in dev only; a collision needs two instances of one stack that differ only by a port, plus a doc id with a colon chosen by a sharing peer.
- Scope: `model/search`, the `files_v1` and `share_scopes_v1` indices.

## 2026-11-25, [Architecture] Search scopes list the member addresses until #5395

- Decision: `active_member_principals` holds the lowercased hosts of the members who accepted a drive; the search uses them as is until it also checks that the caller holds the sharing (#5395).
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5260#discussion_r4681654061)
- Why: the check reads the caller's sharings, so it belongs in the search query, which is a later change of the stack.
- Scope: `model/search`, the `share_scopes_v1` index.

## 2026-11-25, [Product] Search leaves out the trash

- Decision: the search does not return trashed files and folders, as ADR 008 says.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5261#discussion_r4695299650)
- Why: Drive shows search results without a trashed state, and the trash has its own view; showing trashed hits needs that display first.
- Scope: `model/search`, `POST /files/search`.

## 2026-11-25, [Product] Search drops the hits of an owner missing from the stack cluster

- Decision: `VisiblePaths` drops a drive hit whose owner is not in the global CouchDB, instead of returning it with an empty path as a drive owned outside of the stack cluster.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5266#discussion_r4631076331)
- Why: the indices only hold docs written by the instances of this stack cluster, so a missing owner is a deleted instance whose purge failed; its former members must not keep finding its file names.
- Scope: `model/search`, `POST /files/search`; drives of other stack clusters wait for the federated search.

## 2026-11-25, [Product] Search does not fold names stored in NFD yet

- Decision: the search index folds accents only in names stored composed (NFC); a name stored decomposed (NFD) keeps its marks apart and a search inside its words can miss, until #5394 is done.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5273#discussion_r4681187611)
- Why: the gap is older than the multilingual folding and also hits Latin names, so it gets its own change.
- Scope: `model/search`, the `cozy_files_v1` index.

## 2026-11-25, [Product] Search folds only the common two-letter letters before the n-grams

- Decision: `filename_fold` expands `ß æ œ þ` before the names are cut in n-grams; rarer letters that `asciifolding` expands to two letters (`ﬁ`, `ĳ`, `ǆ`…) are folded after, so they match a whole word or its start but not a search starting inside the word.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5273#discussion_r4681187921)
- Why: these letters are rare in file names and still match whole words through `name.prefix`.
- Scope: `model/search`, the `cozy_files_v1` index.

## 2026-11-25, [Product] Recipients find the file of a single-file drive by search

- Decision: the scope doc of a single-file drive lists its file (`root_file_id`); the search matches it on `resource_key` and shows it without a path. The other files of its folder stay hidden.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5260#discussion_r4681694076)
- Why: a recipient must find the files shared with them, and the parent folder of that file is not shared, so its folder key cannot be used.
- Scope: `model/search`, the `share_scopes_v1` and `files_v1` indices.

## 2026-11-26, [Product] Search indexes the names composed (NFC)

- Decision: the stack composes (NFC) the names before indexing them and the queries before sending them, and keeps a name that differs from its NFC form, as stored, in `display_name`, which the hits return. Replaces "Search does not fold names stored in NFD yet".
- Decided by: Anton Shepilov (author), #5394
- Why: NFC composes every script, Hangul and kana included, where dropping the combining marks in the char filter only covers some; the ICU plugin would be a new requirement on the OpenSearch cluster; and the hits keep the name as stored.
- Scope: `model/search`, the `files_v1` index.

## 2026-11-26, [Architecture] Search uses a drive's scope only when the caller holds the drive

- Decision: the search reads the scope docs of the sharings that the caller holds (their ids from the CouchDB index, then one `_mget`), and keeps those whose owner still lists the caller. Replaces "Search scopes list the member addresses until #5395".
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5260#discussion_r4681654061), #5395
- Why: a member can change its address without proof, so the owner's list alone does not show who may search a drive; ADR 008 describes these two steps. Only the ids are read: a scope doc exists only for an active drive and lists only the members who accepted it, while a query on `active` and `drive` read every sharing doc (45 ms for 200 drives in CouchDB, against 3 ms for the ids). So an inactive copy counts as held: its hits show file names but cannot be opened, as the drive routes answer 403. A revoked member finds the drive until the next index job of the owner. A member who claims the address of another instance and sends it a sharing request shows it names that this member can read, until the support of moved instances is removed. Reading the copies would add 23 ms for 200 drives, where the search takes 36 to 40 ms under the load test of #5409 ([review comment](https://github.com/linagora/cozy-stack/pull/5401#discussion_r4738335027)).
- Scope: `model/search`, `POST /files/search`.

## 2026-11-26, [Tech] Search matches the caller's own files by the instance id

- Decision: the file docs store the id of their instance in the global CouchDB (`owner_uid`), and the search matches the caller's own files on it instead of the domain. The purge of a destroyed instance stays best-effort.
- Decided by: Anton Shepilov (author), #5398, [review comment](https://github.com/linagora/cozy-stack/pull/5259#discussion_r4682884488)
- Why: the purge can fail or run before a last index job writes, and the domain of a destroyed instance can be reused; the instance id is new at each creation, so the new instance never sees the leftovers, whatever happens to the purge. The drive hits still match on keys built from the domain: the path check drops the leftover ones, except the file of a single-file drive that was at the root, as the root folder has the same id on every instance; only its former members see its name ([review comment](https://github.com/linagora/cozy-stack/pull/5404#discussion_r4737651563)). The leftovers of a domain that is not reused stay in OpenSearch until something deletes them.
- Scope: `model/search`, the `files_v1` index, `POST /files/search`.

## 2026-11-27, [Tech] Search purges a deleted instance after its databases, without retry

- Decision: `Destroy` removes the search documents of an instance after its CouchDB databases are deleted, and a failure is only logged: nothing retries it.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5266#discussion_r4717666580)
- Why: an index job reads its checkpoint and the changes from CouchDB, so no new job can write after the purge; and a deletion that fails before the databases keeps the instance with its documents. A failed purge leaves documents that an instance created again with the domain finds, until #5398.
- Scope: `model/instance/lifecycle`, `model/search/purge`.

## 2026-11-27, [Tech] Search purges in background OpenSearch tasks

- Decision: the purge starts one throttled `_delete_by_query` task per index (1000 documents per second), and does not wait for it.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5266#discussion_r4717669927)
- Why: a synchronous delete grows with the instance and fails past the 10 s timeout of the client, and it ran unthrottled on indices shared by all the instances; the purge is best effort, so not seeing the failures of the tasks loses little.
- Scope: `model/search/purge`, `pkg/opensearch`.

## 2026-11-27, [Tech] Search accepts a rare duplicate trigger

- Decision: `EnsureSearchTrigger` looks for the trigger by type and worker, and adds one when none is found, with no lock: two calls at the same time, or a CouchDB error while looking, can add a second trigger.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5267#discussion_r4718553019)
- Why: the jobs of a duplicate find nothing left to index, as the index lock serializes them, so the data stays right; preventing it needs a lock or a fixed trigger id in the job scheduler, which is not worth it for a rollout command.
- Scope: `model/job`, `cozy-stack search enable`.

## 2026-11-27, [Tech] Search writes a scope doc without checking its owner

- Decision: `UpsertScope` writes the scope doc of a drive on its sharing id without reading it first, unlike `DeleteScope`, which leaves the doc of another instance alone.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5268#discussion_r4718930880)
- Why: only the owner of a drive writes its scope doc, and only a move gives two instances of the stack the same owned sharing; moving an instance is switched off, and its support will be removed.
- Scope: `model/search`, the `share_scopes_v1` index.

## 2026-11-27, [Product] Search indexes the content of vendor folders

- Decision: the indexer skips the content of `node_modules`, `.git`, `.venv`, `__pycache__` and `.next`, but not of `vendor`, unlike the first list of ADR 008 §4.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5270#discussion_r4721974195)
- Why: people also name a folder `vendor` for their own documents, such as those of their suppliers, and its content would be missing from search with nothing to tell them; the libraries of a code project in a `vendor` folder cost only index space and some noise.
- Scope: `model/search`, ADR 008 (#5262).

## 2026-11-30, [Tech] A search reset indexes in place, without purge

- Decision: `Reset` drops the checkpoints of an instance and pushes a job, and does not delete its documents first.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5267#discussion_r4739476286)
- Why: the feed read from its start also has the deleted files, so the job overwrites or deletes the documents; the purge is a background task, so it could delete files that the job had just indexed, and a failed one pushed no job. The document of a file that CouchDB has forgotten (no tombstone, as after a restored database) stays until the instance is destroyed.
- Scope: `model/search`, `cozy-stack search reset`.

## 2026-11-30, [Tech] Search takes a list of OpenSearch nodes, with its own failover

- Decision: `search.opensearch.url` takes several URLs, as a list or separated by commas; a stack process sends the requests to the nodes in turn, and skips a node that fails for 1 minute, doubled at each new failure up to 30 minutes, as the official Go client does: a skipped node is only tried when the other nodes cannot be reached. When its time is over, it is in turn again, and taken back once an answer from it is read; a connection lost while reading is a failure, and an older answer does not clear a newer failure. A request is only tried on the next node when no connection to it could be opened (DNS, dial, proxy or TLS), the dial taking at most 2 s (DNS lookup included); redirects are not followed, as a failed one would hide a request that was sent. In a list of comma-separated URLs, a comma not followed by `http://` or `https://` stays in its URL, as older configs had one URL.
- Decided by: Anton Shepilov (author)
- Why: a DNS name with all the addresses makes many searches wait 5 to 10 s or time out while a host is silent (measured); the official Go client adds the AWS SDK modules and background health checks, and by default sends a write again after a dropped connection. In turn, and not one node per process, so that a node that comes back gets its share of the requests again. A node that accepts the connections but does not answer costs one 10 s timeout, and an answer with an error (502, 503) does not skip the node.
- Scope: `pkg/opensearch`, `search` config.

## 2026-12-01, [Product] Contact suggestions search the databases when the calendar side service finds nobody

- Decision: `GET /contacts/suggest` searches people in the databases also when the calendar side service answers an empty list, and not only when the call fails.
- Decided by: Anton Shepilov, in an agent session on 2026-12-01
- Why: the service answers an empty list for a user whose domain it does not know ([twake-calendar-side-service#1671](https://github.com/linagora/twake-calendar-side-service/issues/1671)), so nobody could be found; the cost is a scan of the contacts for a text that matches no one.
- Scope: `model/sharing/suggest.go`, ADR 005.

## 2026-12-01, [Architecture] Only the antivirus worker writes a verdict

- Decision: a file write whose content is unchanged keeps the stored `antivirus_scan`, whatever the new doc carries; a new content gets `pending`, or `skipped` above `max_file_size`, in the same write; only the antivirus worker writes a verdict.
- Decided by: Anton Shepilov (reviewer), [review comment](https://github.com/linagora/cozy-stack/pull/5352#discussion_r4669767890), accepted by Erwan Guyader (author) in an agent session on 2026-12-01.
- Why: a doc built from the local one, as in a sharing upload, can carry the verdict of the previous content, which would mark unscanned bytes as clean.
- Scope: `vfs.SetAntivirusScan`, used by the CouchDB and sharing indexers, and `worker/antivirus`.

## 2026-12-01, [Product] Antivirus feeds drop files whose scan failed

- Decision: a file whose download is forbidden and whose antivirus status is `error` is left out of the changes feeds, never replaced by a deleted entry; only `infected` gets a deleted entry, when `pending` allows the download.
- Decided by: Anton Shepilov (reviewer), [review comment](https://github.com/linagora/cozy-stack/pull/5353#discussion_r4696401536), accepted by Erwan Guyader (author) in an agent session on 2026-12-01.
- Why: `error` comes from a failed scan (ClamAV down or timing out), tells nothing of the content and is never scanned again, so a deleted entry would make Desktop trash every file uploaded during an outage, even on the uploading computer.
- Scope: `web/files` (`FilterAntivirusBlockedDocs`), `GET /files/_changes`, the shared drive feeds and `GET /data/io.cozy.files/_changes`.

## 2026-12-01, [Product] Only Desktop clients get antivirus-filtered feeds

- Decision: the changes feeds hide the antivirus-blocked files only from the OAuth clients whose `client_kind` is `desktop`, as [#5354](https://github.com/linagora/cozy-stack/pull/5354) does for `POST /files/_find`; the other clients, web and mobile apps included, keep seeing them.
- Decided by: Anton Shepilov (reviewer), [review comment](https://github.com/linagora/cozy-stack/pull/5353#discussion_r4696401549), accepted by Erwan Guyader (author) in an agent session on 2026-12-01.
- Why: the mobile apps replicate the shared drives through these feeds into PouchDB, and would delete an infected file from their local database instead of showing its antivirus status.
- Scope: `GET /files/_changes`, the shared drive feeds and `GET /data/io.cozy.files/_changes`.

## 2026-12-02, [Product] The uploader of a blocked file keeps its left-out changes

- Decision: a change that the antivirus filter leaves out of a changes feed is kept for the OAuth client named in `cozyMetadata.uploadedBy.oauthClient.id`; a change replaced by a deleted entry stays so for every client. A Desktop client that only had an older version keeps its stale revision, a limit listed in `docs/workers.md`.
- Decided by: Anton Shepilov (reviewer), [review comment](https://github.com/linagora/cozy-stack/pull/5353#discussion_r4768043829), accepted by Erwan Guyader (author) in an agent session on 2026-12-02.
- Why: Desktop names the revision of its upload in `If-Match`; without the verdict revision, its next change of the file gets a `412` that it retries forever with a user alert, while it already has the content and downloads nothing.
- Scope: `web/files` (`FilterAntivirusBlockedDocs`), the Desktop changes feeds.

## 2026-12-02, [Tech] Flags take the organization ID of the instance

- Decision: `GetFlags` replaces `{orgId}` in string values by the organization ID of the instance, and drops the flag when that ID cannot be part of a host.
- Decided by: Quentin Valmori
- Why: a standalone app opens the URL held by its flag, and the chat of an organization has its own host; the URL follows from the organization, so one flag on the context covers every member without syncing a value per instance.
- Scope: `model/feature`, the flags read by the apps and by `client_url_flag` and `service_url_flag`.

## 2026-12-02, [Product] Shortcuts refuse only the script schemes

- Decision: a shortcut URL is refused when its scheme is `javascript`, `data` or `vbscript`, read as browsers do (without tabs and newlines, after the leading spaces and control characters); any other URL is kept, even one that `url.Parse` refuses.
- Decided by: agent ([#5486](https://github.com/linagora/cozy-stack/issues/5486)), and Anton Shepilov (reviewer) for the URLs that do not parse ([review comment](https://github.com/linagora/cozy-stack/pull/5502#discussion_r4773543652)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the `.url` files synced from Windows can point to `file:`, `mailto:` or `smb:`, and safe URLs such as `https://example.com/50%-off` do not parse.
- Scope: `pkg/shortcut` (`CheckURL`), `POST /shortcuts`, `GET /shortcuts/:id`, the sharing shortcuts.

## 2026-12-02, [Product] Old versions are checked with their own antivirus status

- Decision: a version keeps the `antivirus_scan` of its file when it is saved, and the version downloads check that status; a version saved before had no status keeps the check on the current content; a verdict for a content replaced during its scan goes to the versions with the scanned `md5sum`.
- Decided by: agent ([#5477](https://github.com/linagora/cozy-stack/issues/5477)), and Anton Shepilov (reviewer) for the versions without a status and the replaced content ([review comment](https://github.com/linagora/cozy-stack/pull/5497#discussion_r4773542990), [review comment](https://github.com/linagora/cozy-stack/pull/5497#discussion_r4773542998)).
- Why: the bytes of an infected file stayed downloadable from its old version once the file was overwritten with a clean content.
- Scope: `vfs.NewVersion`, the version downloads of `web/files`, `worker/antivirus`.

## 2026-12-02, [Infra] The default config certifies the Twake Drive app on iOS

- Decision: `flagship.apple_app_ids` lists `KUT463DS29.com.linagora.twakedrive` by default, next to the Cozy apps, so that the app recommended by the install page passes the App Attest certification.
- Decided by: Erwan Guyader, in an agent session reviewing [#5472](https://github.com/linagora/cozy-stack/pull/5472) on 2026-12-02.
- Why: since #5472 the install page sends users to Twake Drive, which a default config only accepted after the code sent by mail.
- Scope: `cmd/serve.go`, `cozy.example.yaml`, iOS only.

## 2026-12-02, [Infra] Pending: the Android certification of the Twake Drive app

- Options: add `com.linagora.twakedrive`, the digest of its Play signing certificate and the Play Integrity keys of its Google Cloud project to the default `flagship` config; or leave them to the config of each deployment.
- Decided by: to be decided by the Twake Drive mobile maintainers with a cozy-stack maintainer; raised by Erwan Guyader on 2026-12-02 while reviewing [#5472](https://github.com/linagora/cozy-stack/pull/5472).
- Why: the stack checks all four values, and the digest and the keys are not published anywhere it can read them.
- Scope: `cmd/serve.go`, `cozy.example.yaml`, Android only.

## 2026-12-02, [Product] The sharing discovery form handles twake.app as a flat domain

- Decision: `consts.KnownFlatDomains` lists `twake.app`, so an address typed as `alice-drive` or `alice-drive.twake.app` on the discovery form becomes `alice.twake.app`.
- Decided by: Erwan Guyader, in an agent session reviewing [#5472](https://github.com/linagora/cozy-stack/pull/5472) on 2026-12-02.
- Why: twake.app instances are `<slug>.twake.app` with a slug of letters and digits, and their apps are `<slug>-<app>.twake.app`, so the part after the dash is always an app.
- Scope: `ClearAppInURL` in `web/sharings`, the only user of the list.

## 2026-12-01, [Architecture] Applicative accounts go through a stack proxy to LDAP-REST

- Decision: `/settings/app-accounts` forwards the list, creation and revocation of the applicative accounts to LDAP-REST for the instance owner, signed with HMAC, for the Settings app only and behind the `settings.applicative-accounts.enabled` flag. The stack stores nothing about them.
- Decided by: Quentin Valmori and Anton Shepilov, [ADR 011](adr/011-adr-applicative-accounts-proxy.md) and [linagora/cozy-settings#925](https://github.com/linagora/cozy-settings/issues/925#issuecomment-7305845734).
- Why: Settings is already authenticated against the stack, which reads these accounts anyway for WebDAV.
- Scope: `web/settings`, `model/appaccount`, `app_accounts` configuration per context.

## 2026-12-02, [Architecture] The applicative accounts proxy hides the failures of LDAP-REST

- Decision: the proxy returns the status and body of LDAP-REST as is, except a `401` or a `5xx` of LDAP-REST, which it answers with `502 Bad Gateway`.
- Decided by: Julien Ficheux, in an agent session on 2026-12-02 ([#5491](https://github.com/linagora/cozy-stack/pull/5491)).
- Why: a `401` of LDAP-REST means a wrong stack credential, which the client would take for an expired session of the user.
- Scope: `/settings/app-accounts` routes.

## 2026-12-02, [Architecture] The applicative accounts proxy finds the owner by the instance email

- Decision: the LDAP-REST `:user` is `Instance.Email`, not the email of the settings document that ADR 011 names (`SettingsEMail`). An instance without it gets `404 Not Found`.
- Decided by: Julien Ficheux, plan approved in an agent session on 2026-12-02 ([#5491](https://github.com/linagora/cozy-stack/pull/5491)).
- Why: `Instance.Email` is unique across instances, the settings email is not.
- Scope: `model/appaccount`.

## 2026-12-02, [Product] The email cannot be changed in a context with applicative accounts

- Decision: `POST /settings/email`, `POST /settings/email/resend` and `GET /settings/email/confirm` answer `403 Forbidden` when the context has an `app_accounts` configuration or is signup-managed: a pending change cannot be resent or confirmed either.
- Decided by: Julien Ficheux, in an agent session on 2026-12-02 ([#5491](https://github.com/linagora/cozy-stack/pull/5491)).
- Why: the instance email names the owner of the applicative accounts in the directory, so a user who changes it reaches the accounts of someone else.
- Scope: `web/settings`, contexts with `app_accounts`.

## 2026-12-03, [Architecture] A profile update keeps the email of the applicative accounts owner

- Decision: in a context with `app_accounts`, a profile update does not copy the settings email into `Instance.Email`; only an explicit change from an admin or the cloudery (the `Email` or `FromCloudery` options of `lifecycle.Patch`) moves it.
- Decided by: Julien Ficheux, in an agent session on 2026-12-03, on a [review comment](https://github.com/linagora/cozy-stack/pull/5491#discussion_r4782736920) of Anton Shepilov.
- Why: the instance email names the owner of the applicative accounts in the directory, so bringing back a drifted email on an unrelated update would silently switch the accounts the user manages.
- Scope: `model/instance/lifecycle` (`Patch`), contexts with `app_accounts`.

## 2026-12-06, [Architecture] Chat completions name the instance as their user, except with the key of the user

- Decision: every chat completion the stack asks openRAG, for the assistant (with the documents or without them) or relayed on `POST /ai/v1/chat/completions`, carries the body field `user` set to `instance:<domain>`, the domain of the instance that makes the request, and the relay replaces the `user` its client sent. The one exception is a query of the assistant that goes with the key of the user (`metadata.llm_override`, built from the account of an external LLM provider): it carries no `user`.
- Decided by: agent, from the proposal of [#5526](https://github.com/linagora/cozy-stack/issues/5526), in [PR #5527](https://github.com/linagora/cozy-stack/pull/5527); the exception of the key of the user was decided by the author of the PR on 2026-12-06; to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the stack knows the instance behind every model request, and the `user` field of the body is where a gateway or openRAG reads whose a call is; the value must come from the instance the stack authenticated, never from a client. With the key of the user, the user pays that provider: there is nothing to count, and the provider should not receive the identifier of the instance. The relay never leaves the `user` out, so that no field of a client can turn it off.
- Scope: `model/rag` (the `rag-query` job), `web/ai` (`POST /ai/v1/chat/completions`); `POST /ai/v1/tools/execute` is not a chat completion (its body is a multipart form) and is left as it was.

## 2026-12-07, [Architecture] A query leaves the user out only when it sends the key of the user

- Decision: a query of the assistant carries no `user` only when `metadata.llm_override` has a non-empty `api_key`; a query whose override gives a model or a URL but no key names the instance like any other. This replaces the exception of the decision of 2026-12-06 "Chat completions name the instance as their user, except with the key of the user", which left the user out whenever `llm_override` was there.
- Decided by: the cozy-stack maintainer who reviews [PR #5527](https://github.com/linagora/cozy-stack/pull/5527), in a [review comment](https://github.com/linagora/cozy-stack/pull/5527#discussion_r4822790210).
- Why: the assistant and its account are documents of the user, who can leave the key out (no password, or credentials the stack cannot read). The override then carries a model or a URL only, and openRAG may serve the call with its own settings, on the deployment, counted for nobody. Only a key that is sent means that the user pays that provider.
- Scope: `model/rag` (the `rag-query` job); the relay `POST /ai/v1/chat/completions` is unchanged, it never leaves the `user` out.

## 2026-12-07, [Infra] The quota service is the `ai_quota` section of the config, and absent means off

- Decision: the quota service of the deployment is named by `ai_quota.url`, `ai_quota.api_key` and `ai_quota.timeout` (500 ms unless set), one section for the whole stack and not one per RAG server, and without `ai_quota.url` the stack asks no admission and works as before, while a `url` with no `api_key`, an invalid `url` or an invalid `timeout` stops the stack at start.
- Decided by: agent (the pull request stacked on [#5527](https://github.com/linagora/cozy-stack/pull/5527)), from the contracts of the quota service, to be confirmed by the cozy-stack maintainer who reviews it.
- Why: the quota service is one per deployment, while the RAG servers are chosen per instance, so its address does not belong in the `rag` section; a deployment without it must not change, and a half-written section must not silently turn the quotas off.
- Scope: `pkg/config/config` (`AIQuota`), `cozy.example.yaml`, `docs/ai.md`.

## 2026-12-07, [Architecture] The stack asks the quota service once, and goes on when it has no answer to use

- Decision: before the work that consumes AI units for an instance, the stack asks `POST /v1/admission` of the quota service, naming the instance as the user (`instance:<domain>`), once, within `ai_quota.timeout`, and when the answer does not come in time, is an error or is not an answer the contracts allow (an unknown window, no reset time, a delay of more than 400 days), the work goes on, the failure is logged and counted in `ai_admission_requests_total{outcome="error"}`, and the request is not tried again.
- Decided by: agent (the pull request stacked on [#5527](https://github.com/linagora/cozy-stack/pull/5527)), to be confirmed by the cozy-stack maintainer who reviews it and by the quota service team: the contracts of the quota service have a caller time out after 500 ms and let the call go on, and its architecture decision leaves open what cozy-stack does when it has no answer, with letting the work go on as the expected rule; the single try, the counter to alert on and the limit of 400 days are the choice of the agent.
- Why: the stack must not go down with the quota service, and a second try would hold the request of a user past the deadline the contracts give; a counter is what an operator can alert on, a line in the logs is not.
- Scope: `model/rag` (`Admit`), `pkg/metrics`.

## 2026-12-07, [Product] A refused query ends with an error event that gives the window and the reset time

- Decision: when the quota service refuses a query of the assistant, the `rag-query` job does not call openRAG, publishes the `error` event of the chat with the message of the quota contracts (`AI usage limit reached: <window> window. It resets at <resets_at>.`) and the fields `type` (`ai_quota_exceeded`), `window` and `resets_at`, saves nothing in the conversation and ends without error, while a query that goes with the key of the user (a non-empty `api_key` in `metadata.llm_override`) is not asked about, so the quota never refuses it, and a query whose override has a model or a URL but no key is asked about like any other.
- Decided by: agent (the pull request stacked on [#5527](https://github.com/linagora/cozy-stack/pull/5527)), from the contracts of the quota service, to be confirmed by the cozy-stack maintainer who reviews it and by the quota service team, which has not decided what the quota does for a call that names no user; not asking with the key of the user follows the decisions of 2026-12-06 and 2026-12-07 that only a query that sends the key of the user names no user.
- Why: the clients already show the `error` event where they show `POST status code: 429` today, and the fields let them word the window and the time in the language and the zone of the user, while the message keeps the wording the apps parse. The user pays the provider whose key it is: there is nothing to count, and a call without a user is not asked about. An override without a key does not make the call the user's, and the user, who owns the account, could turn the quota off by leaving the key out.
- Scope: `model/rag` (`Query`, the `error` event of the chat), `docs/ai.md`.

## 2026-12-07, [Product] The chat completions relay refuses with the answer of the Twake gateway

- Decision: when the quota service refuses a request on `POST /ai/v1/chat/completions`, the stack answers `429` with `Retry-After` in whole seconds and the error body of the quota contracts (`type` `ai_quota_exceeded`, `code` `"429"`, `provider_specific_fields` with `window` and `resets_at`), before any stream starts, for a streamed request as for the others, and it asks only for a request it would forward, whatever the body of the client says.
- Decided by: agent (the pull request stacked on [#5527](https://github.com/linagora/cozy-stack/pull/5527)), from the refusal format of the contracts of the quota service, to be confirmed by the cozy-stack maintainer who reviews it.
- Why: Scribe of Twake Chat reads the same answer from the gateway, so one reading serves both; a request refused by the stack anyway (permissions, model) does not need a question to the quota service.
- Scope: `web/ai` (`POST /ai/v1/chat/completions`), `docs/ai.md`.

## 2026-12-07, [Architecture] A refused indexing batch waits for a wake-up trigger and loses nothing

- Decision: before a batch of the changes feed (when it has changes) and before each 100 files of the walk of a folder, the `rag-index` worker asks the quota service about `cozy-stack.indexing` as `system` work, and when it refuses it does not start the batch, leaves the checkpoint and its retry count as they are, sets an `@at` trigger on `rag-index` with the message of the job a minute after the reset time (counted from `retry_after_seconds`, so the clock of the quota service does not matter), keeps an existing wake-up of the same message that fires early enough instead of adding another, and ends without error, while the removals (next entry) and the reconciliation of the workspaces are not held back and a walk that waited starts again from its first file.
- Decided by: agent (the pull request stacked on [#5527](https://github.com/linagora/cozy-stack/pull/5527)), from the contracts of the quota service (admission before an indexing batch) and the request that a refused batch waits until the reset time instead of failing, to be confirmed by the cozy-stack maintainer who reviews it.
- Why: a refusal is neither a `4xx`, which skips a file for good, nor a `5xx`, which replays the batch up to 15 times and then gives up; a checkpoint left in place and a trigger at the reset time lose no file. An `@at` trigger has an absolute time and survives a restart of the stack, which an `@in` does not.
- Scope: `model/rag` (`Index`, `reconcileFolder`), `docs/ai.md`.

## 2026-12-07, [Architecture] The removals of the indexing have a position of their own in the changes feed

- Decision: the `rag-index` job goes through the changes feed for what only takes files off openRAG (files deleted or trashed, files that left every knowledge base, the files of a folder trashed or moved out of them), from a position of its own that the checkpoint document keeps in `removals_seq` while it is ahead of `last_seq`, before the batch and whether the quota service admits the batch or not, so that a file deleted at any point of the feed leaves openRAG at once, while the batch, and what sends a file or moves a file between knowledge bases, stays at the checkpoint.
- Decided by: the owner of the AI quotas work, in a session on 2026-12-07, among the options listed in [#5554](https://github.com/linagora/cozy-stack/issues/5554) (removals in the batch that waits only, a second position in the changes feed, or a question to the quota service only before a file is sent); the cozy-stack maintainer who reviews the pull request can still change it.
- Why: taking a file off openRAG costs no AI unit, so it must wait neither for the quota nor for a batch whose files fail, and a file the user deleted must not stay retrievable until the window resets, which is the end of the month for the share kept for background work and longer for the year; the batch has to stay at the checkpoint, so one position cannot do both.
- Scope: `model/rag` (`Index`), `pkg/couchdb` (`Checkpoint`), `docs/ai.md`.

## 2026-12-07, [Architecture] The Settings app reads the AI usage through a route of the stack

- Decision: `GET /ai/usage`, for the Settings app only (`RequireSettingsApp`, as the routes about the owner of the instance), calls `GET /v1/me/usage` of the quota service with the `ai_quota` key and `X-Twake-On-Behalf-Of` set to `email:<address>` of the instance, gives its body as it is with `Cache-Control: no-store`, answers 404 when there is no usage to read (no quota service, an instance with no email, an owner the quota service does not know) and answers 503 when the quota service does not answer within 5 seconds or does not give the usage.
- Decided by: the owner of the AI quotas work, in a session on 2026-12-07, that the Settings app reads its usage through the stack and that the stack names the owner of the instance by email, as the contracts of the quota service record; the guard, the answers and the 5 seconds are agent (the pull request stacked on the one that asks the quota service for admission), to be confirmed by the cozy-stack maintainer who reviews it.
- Why: Settings runs on a host per user, so a call from the browser would need a single sign-on client that accepts every user host, CORS on the quota service and a matching content security policy in cozy-stack, while the stack already holds the key. Only the Settings app reads it because the usage is personal and the page is the one of the owner, as for the applicative accounts. The page can wait a few seconds for the quota service, as nothing goes on without its answer, unlike an admission.
- Scope: `web/ai` (`GET /ai/usage`), `model/rag` (`Usage`), `docs/ai.md`.
