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

## 2026-12-08, [Architecture] The stack serves an iOS setup profile from a cached link

- Decision: `POST /settings/app-accounts/mobileconfig` returns a link valid for 8 minutes holding a random token, under which the stack cache keeps the applicative account for this instance; the public `GET /settings/app-accounts/mobileconfig/:token` answers an unsigned `.mobileconfig` with the password, built from the `settings.applicative-accounts.servers` flag. The token is not encrypted with a stack-wide key. The stack detects no device, serves no HTML page and does nothing for Android, whose link Settings builds on its own.
- Decided by: Julien Ficheux, in the feature conversation of 2026-12-07 (decisions 1, 2 and 5 of [linagora/cozy-settings#935](https://github.com/linagora/cozy-settings/issues/935)), the token changed after the [review of #5565](https://github.com/linagora/cozy-stack/pull/5565#discussion_r4838970779).
- Why: the simplest path that sets up Mail, Calendar and Contacts on a phone without typing the password; a token encrypted with the credentials key could be minted for another instance through `io.cozy.accounts`, and read on a stack without vault keys.
- Scope: `web/settings`, `model/appaccount`, ADR 011.

## 2026-12-03, [Architecture] Pending: the sharing mode is a boundary

- Options: keep checking `drive` in each handler and function that needs it, or check the mode at each entry point (routes, jobs, same-stack calls) and give each mode its own setup, cleanup and field checks behind one internal interface, with the permission docs of a sharing as their own part used by both modes, as proposed in [ADR 013](adr/013-adr-sharing-mode-boundary.md).
- Decided by: to be decided by the cozy-stack maintainers reviewing ADR 013; proposed by Anton Shepilov on 2026-12-03.
- Why: several sharing fixes since October added a mode check that a handler had forgotten, such as a drive accepted by the replication routes.
- Scope: `model/sharing`, `web/sharings`, `web/auth` (the authorize pages), `web/middlewares` and `web/permissions` (the permission docs of a sharing), `worker/share`, starting with the replication routes.

## 2026-12-01, [Product] A member who has not accepted a sharing sees no recipients

- Decision: with a share-interact code, `GET /sharings/recipients/:file-id` gives an empty list to a member who has not accepted, of a drive or of a classic sharing.
- Decided by: Anton Shepilov (author), [review comment](https://github.com/linagora/cozy-stack/pull/5341#discussion_r4742271946)
- Why: the drive routes already answer 404 to them, and no client makes this call with a code today.
- Scope: `web/sharings`, `model/sharing` (`EffectiveRecipientsForMember`).

## 2026-11-23, [Architecture] An action without a result goes to the LLM as a tool call

- Decision: in the history sent to the LLM, an action without a result whose tool the query declares is its tool call, answered by a `tool` message of the stack with the outcome the client wrote; an action of a tool the query does not declare stays described as `(Proposed to the user: name {params})`.
- Decided by: Paul Tran-Van, in a session with an agent (Claude Code), 2026-11-23
- Why: described as text, the LLM wrote its next calls as that text instead of calling the tool, and the apps had to read that text as a call (twake-assistant #182).
- Scope: the chat of the AI assistant, every client; twake-assistant can drop its workaround of #182 once this is deployed.

## 2026-12-02, [Infra] Pull requests commit the bundled assets, CI checks them

- Decision: a pull request that changes `assets/` runs `make assets` and commits `web/statik/statik.go`; the "Check assets" workflow runs `make assets` on pull requests and fails when the bundle differs. The check is not required in branch protection. The "Build assets" workflow still regenerates the bundle after a push to master that changes `assets/`, as a safety net.
- Decided by: Erwan Guyader, in an agent session on 2026-12-02.
- Why: the "Build assets" job pushes with a bot token that fails since 2026-09-04, so 7d409d608 reached production with a stale bundle; a check before the merge catches it without a secret or write access, and the post-merge job still covers updates that reach master directly, such as the Transifex integration.
- Scope: `.github/workflows/assets-check.yml`, `.github/workflows/assets.yml`, `web/statik/statik.go`, every pull request that touches `assets/`.

## 2026-12-09, [Tech] The global flags documents are cached for one minute

- Decision: `GetFlags`, `Enabled` and `EnabledStrict` read the flags documents of a context and the default flags of the global database through the stack cache for one minute, a missing document included; a read only fills an empty entry (`SetNX`), and the admin API stores the copy it reads back after each write, so a read that started before the write cannot bring the old one back. `EnabledFresh` and `NewFreshFlagResolver` read CouchDB as before.
- Decided by: agent ([#5581](https://github.com/linagora/cozy-stack/issues/5581)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: these documents only change when an operator edits them, but each page of an app read both, usually a 404: 12 global GETs per Drive intent opened. A document written directly in CouchDB, or through another node without Redis, shows after at most one minute.
- Scope: `model/feature`, `web/instances` (`PATCH /instances/feature/contexts/:context`, `PATCH /instances/feature/defaults`).

## 2026-12-09, [Tech] The stack chooses the id of an intent

- Decision: `POST /intents` gives the intent a UUIDv7 without dashes as its id before it fills the services, and writes the document once, with `CreateNamedDocWithDB`.
- Decided by: agent ([#5584](https://github.com/linagora/cozy-stack/issues/5584)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the hrefs of the services hold the id, which was the only reason to create the document empty and update it in the same request; the id keeps the 32 hex characters of a CouchDB one.
- Scope: `web/intents` (`createIntent`).

## 2026-12-09, [Tech] A reused token exchange client is written once

- Decision: the token exchange writes the OAuth client for its OIDC session only when the session id or `pending` changes, so a reused client is written once, for `last_refreshed_at`; a failure of that write is logged and the exchange still answers 200, as in the refresh token flow.
- Decided by: agent ([#5583](https://github.com/linagora/cozy-stack/issues/5583)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the first write stored an identical document under a new revision on every exchange, under the locks of the session and the client; it was also the only write whose failure turned a reuse into a 503.
- Scope: `web/auth` (`bindTokenExchangeOIDCSession`), `POST /auth/token_exchange`.

## 2026-12-09, [Tech] A request reads the manifest of a webapp once

- Decision: `middlewares.GetWebapp` keeps the manifests read during a request in its echo context, keyed by instance and slug; the OAuth permissions of a linked app, the token exchange (CORS and client parameters), the session code grant and the JSON:API of an intent use it. `ParseJWT` empties it, so a websocket reads them again at each new token. `FillServices` uses the manifests it lists instead of reading each one again. Nothing is cached across requests.
- Decided by: agent ([#5582](https://github.com/linagora/cozy-stack/issues/5582)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: an intent read the manifest of its client app 7 times over 3 requests; a cache across requests would have to follow installs, updates and uninstalls on every node, for permissions.
- Scope: `web/middlewares` (`GetWebapp`, `GetForOauth`), `web/auth` (token exchange, `isAppTokenExchangeToken`), `web/intents`, `model/intent` (`FillServices`), `model/app` (`ClientURLFor` replaces `ResolveClientURL`; `ExternalServiceURL` is removed).

## 2026-12-09, [Tech] The intent inlined in its service page has no permissions link

- Decision: the intent that the page of its service inlines (`<script id="cozy-intent">`) keeps the `self` link but not the `permissions` link of the client app. `POST /intents` and `GET /intents/:id` keep both, as `docs/intents.md` documents them.
- Decided by: agent (Twake Hotspot finding 12 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the link costs a `_find` on `io.cozy.permissions` at each serialization, and cozy-interapp reads only the attributes of the inlined intent. Dropping it from the REST answers too would save the other `_find`, but it changes a documented API: that is left to the maintainers.
- Scope: `web/intents` (`NewAPIIntent`), `web/apps` (the intent of a service page).

## 2026-12-09, [Tech] The actor of a request reads the owner's name when it is needed

- Decision: the actor of a request made with a token of the instance owner gets its display name (the public name of the settings, or the domain) the first time `Actor.Name` is called, not when the permissions are resolved.
- Decided by: agent (Twake Hotspot finding 13 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: every authenticated request read `io.cozy.settings.instance` for a name that only the trash of a file or a folder writes.
- Scope: `web/middlewares` (`Actor`), `web/files` (`setTrashCozyMetadata`).

## 2026-12-09, [Tech] A session code writes its login entry in the background

- Decision: when an app page trades a session code for a new session, the redirect does not wait for the login history entry: it is written in a goroutine, and a failure or a panic is logged. The other logins still write it before answering. The GeoIP database is opened once for each version of its file (path, inode, size and modification time) instead of at each login; a replaced reader is unmapped by its finalizer.
- Decided by: agent (Twake Hotspot finding 15 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: each intent frame opened from another app trades a session code, and the write held its 303 for about 6 ms; the entry is an audit trail that nothing in the request reads. Skipping the entry for codes minted by the app token exchange would also be possible, but it changes what the connections page shows: it is left to the maintainers.
- Scope: `model/session` (`StoreNewLoginEntryInBackground`, `lookupIP`), `web/apps` (the `session_code` of an app page).

## 2026-12-09, [Tech] The id of an app's permission doc is cached

- Decision: `getFromSource`, for the permission doc of a webapp or a konnector, keeps the id of the doc in the cache storage for one hour, per instance, type and source, and reads the doc by key. The doc itself is never served from the cache: when the read fails, or the id no longer names a doc of that source (deleted, recreated), the id is dropped and the Mango query runs again, with its retry. Nothing has to clear the cache when the doc is written. The share previews are not cached: there is one per sharing, and an in-memory cache would keep their keys.
- Decided by: agent (Twake Hotspot finding 17 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: every request made with the token of an app ran a Mango `_find` on `io.cozy.permissions`, with a 1 s sleep on error. Caching the whole doc, as the finding suggests, would need its cache to be cleared on every write path of the doc (install, update, `ForceWebapp`, the permissions API, uninstall); caching only the id keeps the reads fresh and turns the query into a read by key.
- Scope: `model/permission` (`getFromSource`).

## 2026-12-09, [Tech] The intents list the apps with only the fields they read

- Decision: `app.ListIntentApps` lists the installed webapps with a Mango query that returns `slug`, `intents`, `client_url_flag` and `service_url_flag`, followed to the end, and lists an app served from a directory with its own manifest instead of its document. `FillServices` uses it, and the service page of an intent, once its intent is checked, lists the apps once for both its `frame-ancestors` and `frame-src` rules. The other app pages, and a page whose `intent` parameter is not checked, keep the `_find` of `ExternalServiceURLs`. A doc that does not decode (a flag that is not a string) is left out with a warning instead of failing the listing; an app served from a directory without a readable manifest keeps its document.
- Decided by: agent (Twake Hotspot finding 14 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: each intent read the full manifests of every app twice with `_all_docs` (`FillServices`, then the frame), plus a third `_find` for the external services, to use four fields. Before, `FillServices` read only the first 100 apps, and an app served from a directory that also had a document answered an intent twice. Caching the listing per instance, as the finding also suggests, would need its cache to be cleared on every install, update and uninstall: it is not done here.
- Scope: `model/app` (`ListIntentApps`, `ExternalServiceURLsOf`), `model/intent` (`FillServices`), `web/apps` (the CSP of an intent page).
