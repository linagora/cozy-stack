# Decisions

Closed: new decisions go in `docs/decisions/`, one file each.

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

## 2026-12-10, [Product] A member on their own plan keeps it when the organization's plan changes

- Decision: an instance with `plan_overridden` is skipped by `domain.subscription.changed`; its feature sets and disk quota change only through the admin API. The Cloudery sets the flag with the member's plan, and puts the organization's plan back when it clears it.
- Decided by: Khaled FERJANI, on 2026-12-10.
- Why: an organization's admin can put a member on another plan than the organization's.
- Scope: `pkg/rabbitmq` (`DomainSubscriptionChangedHandler`), `model/instance/lifecycle`, `PATCH /instances/:domain`.

## 2026-12-10, [Infra] GitHub dispatches shared DEV load tests to the load VM

- Decision: a manual workflow on master runs the selected scenarios from the load VM against the Stack revision already deployed on shared DEV.
- Decided by: Anton Shepilov, in a private discussion on 2026-12-10.
- Why: developers need to repeat individual workloads after deploying a change and compare the results with earlier runs in Grafana. The VM already owns the fixture credentials, DEV lock, budgets and report history.
- Cancellation: the runner user's systemd manager owns the campaign. Closing the dispatch pipe signals the campaign to stop and lets fixture cleanup finish under the DEV lock after the Actions shell exits. [PR review](https://github.com/linagora/cozy-stack/pull/5599#discussion_r4873196448)
- Scope: the DEV load workflow, the load VM and `tests/load`.

## 2026-12-10, [Tech] Search bounds work on Office archive directories

- Decision: content extraction skips an Office archive if reading its directory takes over 1 MiB of ZIP reader requests or the archive has more than 4096 entries.
- Decided by: agent following the [review of #5576](https://github.com/linagora/cozy-stack/pull/5576#discussion_r4849495862), limits to be confirmed by the cozy-stack maintainer.
- Why: the ZIP reader builds the directory in memory before it returns, and even an empty entry takes work to open.
- Scope: Office file content extraction in `model/search`.

## 2026-12-10, [Tech] Office text extraction limits each XML token

- Decision: the extractor gives the XML decoder 1 MiB per token and keeps up to 4 MiB of raw text across the archive.
- Decided by: agent following the [review of #5576](https://github.com/linagora/cozy-stack/pull/5576#discussion_r4849495856), token limit to be confirmed by the cozy-stack maintainer.
- Why: the decoder must build an entire token before the extractor can copy its text.
- Scope: Office file content extraction in `model/search`.

## 2026-12-10, [Tech] Search retries interrupted PDF extraction

- Decision: SIGTERM, SIGINT and SIGKILL leave PDF extraction retryable. A Ghostscript crash or an ordinary error exit yields no text.
- Decided by: [PR #5597 review](https://github.com/linagora/cozy-stack/pull/5597#discussion_r4873227990).
- Why: a shutdown can interrupt a readable file. SIGKILL also covers memory pressure, so the indexing job must bound retries.
- Scope: PDF content extraction in `model/search` and the future content indexing job.

## 2026-12-10, [Tech] Search accepts a short preamble on PDF uploads

- Decision: the PDF signature must fit in the first 1024 bytes. Search skips ASCII whitespace and an optional UTF-8 byte order mark before passing the signature and the remaining bytes to Ghostscript.
- Decided by: [PR #5597 review](https://github.com/linagora/cozy-stack/pull/5597#discussion_r4873228031).
- Why: PDFs with a leading newline or byte order mark can contain readable text, and Ghostscript also interprets other formats.
- Scope: PDF content extraction in `model/search`.

## 2026-12-10, [Tech] The GeoIP database stays open between logins

- Decision: the login history keeps the GeoIP reader open and opens it again only when its file changes (another inode or modification time). The former reader is not closed: its finalizer unmaps it once no lookup uses it.
- Decided by: Anton Shepilov, splitting [#5588](https://github.com/linagora/cozy-stack/pull/5588) (Twake Hotspot finding 15 of the scenario `intent-session`).
- Why: each login mapped the whole database file again, and each intent frame opened from another app is a login.
- Scope: `model/session` (`lookupIP`).

## 2026-12-08, [Tech] The first retries of a Redis lock are close

- Decision: a caller that waits for a Redis lock tries again after 1/16 of `WaitRetry` (6 ms), then doubles the wait up to `WaitRetry` (100 ms), instead of waiting 100 ms before each retry.
- Decided by: agent, in a session of Anton Shepilov on 2026-12-08, to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: most locks are held for a few milliseconds, and a fixed wait made every lock that was not free at the first try cost at least 100 ms.
- Scope: `pkg/lock` (Redis locks); a caller that waits sends up to 4 more requests to Redis.

## 2026-12-08, [Architecture] The stacks of a cluster share the read locks

- Decision: a Redis lock held for reading is a sorted set at the key of the lock, with one member per reader of any stack, scored with the end of its lease on the clock of Redis. Held for writing, it stays a string with the token of the writer, at the same key: stacks of the previous version and of this one exclude each other during a deployment. Only the exclusion holds then: a stack of the previous version does not tell the readers that its writer waits, so its writes can time out on a busy instance, and its `RLock` fails while the readers of the new stacks hold the key. The deployment must not stay half done.
- Decided by: Anton Shepilov, in an agent session on 2026-12-08.
- Why: the readers were counted in the memory of the stack that held the key, so the readers of two stacks excluded each other like writers, which delayed the reads of the VFS of an instance used from several stacks, like the owner of a shared drive.
- Scope: `pkg/lock` (Redis locks). The Redis user of the instance locks also needs `TYPE`, `TIME`, `ZADD`, `ZREM`, `ZREMRANGEBYSCORE`, `ZCARD`, `ZSCORE`, `ZRANGE` and `PEXPIREAT` when its ACL lists commands; a lock only taken for writing needs `TYPE`. Redis must be 5 or later.

## 2026-12-08, [Tech] A writer that waits for a Redis lock stops the new readers

- Decision: a writer that finds readers on a Redis lock adds a `!writer` member to the sorted set, valid for 3 retries (300 ms) and renewed at each retry. No stack accepts a new reader while it is there.
- Decided by: agent, in a session of Anton Shepilov on 2026-12-08, to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: with the readers of every stack on one lock, readers that overlap never leave it free. In a local run of 25 s with 64 readers and 4 writers on 4 stacks, the writers got the lock 4 times and timed out 4 times without it, against 405 times and no timeout with it. The in-memory lock (`sync.RWMutex`) already does it.
- Scope: `pkg/lock` (Redis locks). A goroutine must not take again a read lock that it holds, as with `sync.RWMutex`: no caller does.

## 2026-12-10, [Tech] The stack picks the id of a new intent

- Decision: `POST /intents` gives the intent a UUIDv7 in hex (32 characters, like a CouchDB id) before it fills the services, and writes it once: `Intent.Save` creates an intent without a revision, with its id when it has one.
- Decided by: Anton Shepilov, splitting [#5588](https://github.com/linagora/cozy-stack/pull/5588) ([#5584](https://github.com/linagora/cozy-stack/issues/5584)).
- Why: the hrefs of the services hold the id, which was the only reason to create the intent empty and update it in the same request.
- Scope: `web/intents` (`createIntent`), `model/intent` (`Save`).

## 2026-12-11, [Tech] Intent ids use the standard UUID format

- Decision: Replaces the id format in the decision of 2026-12-10, "The stack picks the id of a new intent": `POST /intents` uses the dashed UUIDv7 string.
- Decided by: Anton Shepilov, accepting the [review suggestion](https://github.com/linagora/cozy-stack/pull/5608#discussion_r4878146301) in the agent session of 2026-12-11.
- Why: intent ids are passed as strings, and the standard UUID format already appears in the API examples and elsewhere in the stack.
- Scope: `web/intents` (`createIntent`), intent ids in API responses and service URLs.

## 2026-12-11, [Tech] Upserts tolerate concurrent database creation

- Decision: `Upsert` continues writing when another request creates its missing database, and returns other database creation errors without attempting the document write.
- Decided by: Anton Shepilov, accepting the [review follow-up](https://github.com/linagora/cozy-stack/pull/5608#discussion_r4878146286) in the agent session of 2026-12-11.
- Why: a database created by another request is ready to use, as for named document creation.
- Scope: `pkg/couchdb` (`Upsert`).
## 2026-12-11, [Architecture] Organizations get a configuration level of their own

- Decision: one document per organization, in the global `secrets` database with the organization ID as its ID, holds the sections of `cozy.yaml` for that organization and overrides the member's context. v1 holds `office` and `contexts.features`, written by the cluster admin API only; org admins write `office` from v2.
- Decided by: Anton Shepilov (author), in an agent session on 2026-12-11, [ADR 017](adr/017-adr-organization-config.md) and [review comment](https://github.com/linagora/cozy-stack/pull/5611#discussion_r4886830491).
- Why: organizations need their own OnlyOffice server and flags without a deploy. The global database needs no lookup of the organization instance, works for organizations without one, and keeps the secrets out of its export.
- Scope: `model/orgconfig`, `model/office`, `model/feature`, `/instances/organizations/:org_id/config`.

## 2026-12-11, [Product] Organization flags beat the plan, except for members on their own plan

- Decision: flags resolve as instance, organization, manager, context, defaults; for a member with `plan_overridden`, the manager comes before the organization.
- Decided by: Anton Shepilov (author), in an agent session on 2026-12-11, [review comment](https://github.com/linagora/cozy-stack/pull/5611#discussion_r4886830437).
- Why: the organization's plan is written on every member, so with the manager first a cluster admin could not change a flag of the plan for one organization.
- Scope: `model/feature` (`GetFlags`, `resolveEnabled`).

## 2026-12-11, [Infra] The drive usage reports need Redis

- Decision: the windows and the daily schedule of the drive usage reports are held in Redis, shared by the stack processes, as for the drive activity digest; a stack without Redis reports no drive usage, even with `drive_usage.enabled`.
- Decided by: Montassar Ghanmy, in an agent session on 2026-12-11.
- Why: the stack processes must agree on one report per window and one daily sweep, and Redis is what they already share for that.
- Scope: `model/driveusage`, contexts with `drive_usage.enabled`.

## 2026-12-11, [Architecture] The first stack process that sees the daily drive usage reports due sends them

- Decision: every stack process checks each minute whether the daily reports are due; the first one to claim the Redis key `drive-usage:sweep` (for an hour, then for 24 hours once it has pushed them all) pushes a report job for every instance of an organization in a context with `drive_usage.enabled`.
- Decided by: Montassar Ghanmy, in an agent session on 2026-12-11.
- Why: the stack processes have no leader, and one claim in Redis keeps a single sweep a day across them; a sweep that stops midway is done again an hour later, which the absolute reports make harmless.
- Scope: `model/driveusage`.

## 2026-12-11, [Architecture] The trash and versions figure of a drive usage report is capped at its used figure

- Decision: `trashAndVersionsBytes` is at most `usedBytes` in `storage.usage.reported`.
- Decided by: Montassar Ghanmy, in an agent session on 2026-12-11.
- Why: the trash is read apart from the files, so a file destroyed between the reads could make the part outgrow the whole, and Twake Quota dead letters such a report.
- Scope: `model/driveusage`, the `storage.usage.reported` contract with Twake Quota.

## 2026-12-11, [Architecture] The time of a drive usage report is taken before its reads

- Decision: `measuredAt` of `storage.usage.reported` is the time before the usage is read, not after.
- Decided by: Montassar Ghanmy, in an agent session on 2026-12-11.
- Why: a report then holds every change made before its time, so the latest one by `measuredAt`, which Twake Quota keeps, is never behind an older one.
- Scope: `model/driveusage`, the `storage.usage.reported` contract with Twake Quota.

## 2026-12-11, [Product] The drive usage reports go out past the terms of service deadline

- Decision: the `drive-usage` jobs of an instance past its terms of service deadline run, like `sendmail` and `migrations`, while its other jobs are dropped.
- Decided by: Montassar Ghanmy, review of [#5609](https://github.com/linagora/cozy-stack/pull/5609#discussion_r4888525227), 2026-12-11.
- Why: its files still count in the storage of its organization, and an instance blocked before the reports are turned on would never reach Twake Quota.
- Scope: `model/job` (worker dispatch), `model/driveusage`.

## 2026-12-11, [Infra] The load VM runs dispatched campaigns in tmux

- Decision: the runner user's existing tmux server supervises each dispatched DEV campaign. This replaces the systemd user manager in the cancellation rule of “GitHub dispatches shared DEV load tests to the load VM” (2026-12-10).
- Decided by: Anton Shepilov, in a private discussion on 2026-12-11.
- Why: the VM's PAM configuration prevents the user manager from starting. The runner already runs in tmux, which can keep the campaign alive while it stops k6 and cleans up under the shared DEV lock.
- Scope: the manual DEV load workflow and the load VM.

## 2026-12-13, [Infra] A forced DEV campaign stop retains the lock through k6 cleanup

- Decision: after 15 minutes of graceful shutdown, the load VM stops the remaining campaign processes and removes its k6 containers before releasing the shared DEV lock.
- Decided by: Anton Shepilov, accepting the [PR review](https://github.com/linagora/cozy-stack/pull/5618#discussion_r4891179690) on 2026-12-13.
- Why: a container can keep sending requests after its Compose client exits.
- Scope: dispatched campaigns on shared DEV. Docker outages delay lock release until the supervisor can verify cleanup.

## 2026-12-11, [Architecture] An instance that leaves exceeded asks for the shared files it refused

- Decision: when the Twake Quota states stop refusing the writes of an instance, because its pool or its member leaves `exceeded`, it asks the instances it shares with to send again the files they could not send, as a raised disk quota does; for a pool, each instance of the organization that leaves `exceeded` asks, and no other state asks.
- Decided by: Montassar Ghanmy, in an agent session on 2026-12-11.
- Why: the sending instances stop retrying a refused file after a few tries, and asking only on this rare level change keeps the states published each window from calling the sharing peers.
- Scope: `pkg/rabbitmq` (`QuotaStatesHandler`), `model/sharing` (`AskReupload`).

## 2026-12-11, [Infra] The stack declares the quota exchange

- Decision: the `quota` exchange of `cozy.example.yaml` has `declare_exchange: true`, so the stack declares it (topic, durable) on startup, as a producer of `storage.usage.reported`, instead of waiting for Twake Quota to declare it before binding `stack.quota.states`.
- Decided by: Khaled FERJANI, in an agent session on 2026-12-11.
- Why: ADR 076 has `quota` declared by each of its producers, as ADR 002 asks of every producer.
- Scope: `cozy.example.yaml`, `docs/rabbitmq.md`, the `quota` exchange shared with Twake Quota.

## 2026-12-13, [Tech] The search-index job sends partial updates

- Decision: the search-index job writes a file with an `update` action, `doc_as_upsert` and `retry_on_conflict` at 3, instead of an `index` action. The fields that can be empty are sent as `null`, so that a value that is gone is cleared.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-13, as planned by ADR 015 ([#5524](https://github.com/linagora/cozy-stack/pull/5524)).
- Why: the content job of ADR 015 writes `content`, `lang` and `content_md5` in the same documents; an `index` action replaces the whole document, so a rename would drop the text. An update reads and writes the whole document again: about 2 ms for a file with 16 KB of text, 130 ms for 1 MB (ADR 015 notes). A job sends up to 500 changes in one `_bulk` request and the client times out after 10 s, so the content step must bound the text per request or raise that timeout.
- Scope: `model/search` (`bulkActions`), the `files_v1` index.

## 2026-12-08, [Tech] Pointer items use the VFS filename syntax

- Decision: Check `ensure` and `sync.wanted` names against the VFS rule after trimming. Every wanted entry is still checked before deduplication. Keep the extra folder checks and the item-level rejection contract. Trim the fallback instance without requiring it before use. Check the existing UTC year range before checking clock skew, so an unrepresentable `asOf` is reported as such.
- Decided by: agent, to be confirmed by the cozy-stack maintainers during review of [#5528](https://github.com/linagora/cozy-stack/pull/5528).
- Why: The parser should reject names the writer cannot use and distinguish an invalid UTC year from a valid timestamp too far ahead. Neither requires rejecting a whole batch or requiring an unused fallback instance.
- Scope: `model/pointer` item validation; the VFS syntax rule itself is unchanged.

## 2026-12-08, [Architecture] Bound the encoded pointer command batch

- Decision: Reject a `drive.pointer.batch` JSON body larger than 16 MiB before decoding. The 200-item and 10,000-wanted-per-sync limits still apply. Keep the first occurrence of each wanted ID and emit one count-only duplicate warning per valid sync item.
- Decided by: agent, to be confirmed by the cozy-stack maintainers.
- Why: Item counts do not bound decode cost, and duplicate IDs should not multiply or populate log entries. Verify producer payloads before enabling the preview in production.
- Scope: `model/pointer` batch validation.

## 2026-12-11, [Tech] Name the source document ID in pointer commands

- Decision: Name the Go field `DocExternalID` in `BatchItem` and `Wanted`; keep the JSON key `externalId`.
- Decided by: the PR author after [review of #5528](https://github.com/linagora/cozy-stack/pull/5528#discussion_r4885994207).
- Why: This is the source service's document ID, not the Cozy pointer's `fileId`. The Go name can distinguish them without changing producer payloads.
- Scope: `model/pointer` command types.

## 2026-12-11, [Tech] Name the pointer fallback destination explicitly

- Decision: Name the Go field and type `FallbackDestination`; keep the JSON key `fallback`.
- Decided by: the PR author after [review of #5528](https://github.com/linagora/cozy-stack/pull/5528#discussion_r4885935820).
- Why: The fallback identifies both an instance and a folder, not a folder alone. This clarifies the Go types without changing producer payloads or deciding how a future writer chooses the destination.
- Scope: `model/pointer` command types; no writer behavior change.

## 2026-12-11, [Tech] Give pointer operations a Go type

- Decision: Use a string-backed `Operation` type for `BatchItem.Op` and the existing operation constants.
- Decided by: the PR author after [review of #5528](https://github.com/linagora/cozy-stack/pull/5528#discussion_r4885898385).
- Why: This makes the operation vocabulary explicit in Go without changing the JSON strings or rejecting unknown operations at the batch level.
- Scope: `model/pointer` command types and validation tests.

## 2026-12-09, [Tech] `_bulk_docs` sends CouchDB the documents the stack checked

- Decision: `POST /data/:doctype/_bulk_docs` forwards a body rebuilt from the `docs` and `new_edits` the stack decoded, not the body of the client; any other top-level key is dropped.
- Decided by: agent (GHSA-gmqv-cxjp-j56p), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: Go matches JSON keys whatever their case and CouchDB does not, so a body with `docs` and `Docs` passed the checks on one list while CouchDB wrote the other: a design document went through, and the events read past the end of the list.
- Scope: `pkg/couchdb` (`ProxyBulkDocs`), every client that writes with `_bulk_docs`; numbers go through the Go JSON decoder, as on the other data routes.

## 2026-12-13, [Product] Accounts are not shared, and a move does not import them

- Decision: a sharing rule on `io.cozy.accounts` (or `io.cozy.accounts.soft_deleted`) is invalid, on the sharer and on the recipient. The import of a move or of an export skips the documents of these two doctypes; it reads the name of each folder of the archive as CouchDB names the database (any case, `-` or `:` for `.`), so an alias of a doctype cannot miss its special case. A sharing created before keeps its rule, with no migration, but the replication no longer writes the accounts it receives, and a new member cannot join it. The routes that write an account drop a foreign `*_encrypted` field whatever the case of its keys, since the `Account` struct decodes `Auth` or `Credentials_Encrypted` too.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-13.
- Why: the stack seals the credentials of an account with vault keys shared by every instance, so it would decrypt a box taken from another instance, sent by a sharing member or planted in an archive.
- Scope: `model/sharing` (`ValidateRules`, `ApplyBulkDocs`), `model/move` (`importZip`), `model/account` (`DropForeignEncrypted`). After a move, the user creates the konnector accounts again; the imported konnector triggers are deleted at their first run, as their account is missing.

## 2026-12-14, [Infra] Build master on the load VM for local load tests

- Decision: add a local target to the manual load workflow. Build the dispatched master SHA on the VM, start it with the existing Compose volumes and verify its version before sending load. Shared DEV keeps its existing deployment process.
- Decided by: Anton Shepilov requested a VM-local CI build on 2026-12-14.
- Why: a developer can measure master as soon as it lands and compare the selected scenarios with earlier VM runs in Grafana.
- Scope: the load workflow and bundled Stack in `tests/load`.

## 2026-12-14, [Architecture] The member's personal figures get their own route, and the disk usage stays as it is

- Decision: in a context with `quota_states.enabled`, once the pool has a limit, `GET /settings/personal-usage` returns the member's personal limit and usage across the apps, from their Twake Quota state, as `quota` and `used`, and answers 404 without a member state. It needs a read permission on `io.cozy.settings`, so the visitors of a share do not get it. `GET /settings/disk-usage` is left unchanged.
- Decided by: Montassar Ghanmy, with the tech lead, on 2026-12-14.
- Why: `GET /settings/disk-usage` is not to be changed. The attribute names of the disk usage let the clients read both responses the same way.
- Scope: `web/settings` (`personalUsage`), `docs/settings.md`.

## 2026-12-14, [Architecture] The Twake Quota states rewrite the instance only on a level or limit change

- Decision: the instance document keeps the level, limit and version of the pool and member states, and is written only when the level or the limit changes. The member's usage goes in the `io.cozy.settings.personal-usage` document of their database, read by `GET /settings/personal-usage`. The consumer keeps the highest version handled per pool and member in the cache of the stacks, for 30 days, and drops the older states.
- Decided by: Montassar Ghanmy, accepting the [PR review](https://github.com/linagora/cozy-stack/pull/5612#discussion_r4888108283) on 2026-12-14.
- Why: Twake Quota publishes the states at most once per report window while the usage moves, and every instance of the organization rewritten each time makes the updaters that write the instance late fail on a conflict, as the storage migration flip after a full copy. The version in the cache keeps a delayed older state from applying, which storing every newer version did, and a stack that takes over the queue reads it too.
- Scope: `model/instance` (`SetQuotaState`, `SetPersonalUsage`), `pkg/rabbitmq` (`QuotaStatesHandler`), `web/settings` (`personalUsage`). Without the cache entry, the stored versions are the floor again.

## 2026-12-14, [Infra] The stack consumes the Twake Quota states even when no context follows them

- Decision: the stack declares and consumes `stack.quota.states` whenever the queue is in its RabbitMQ config, and acks the states unread while no context sets `quota_states.enabled`. It replaces the 2026-12-11 choice of this pull request, to neither declare nor consume the queue then.
- Decided by: Montassar Ghanmy, accepting the [PR review](https://github.com/linagora/cozy-stack/pull/5612#discussion_r4888108324) on 2026-12-14.
- Why: turning every context off and restarting left a durable queue with no length limit bound to `quota` and no consumer. Acking unread keeps the earlier goal: no CouchDB read without a context that follows the states.
- Scope: `pkg/rabbitmq` (`BuildExchangeSpecs`, `QuotaStatesHandler`), `cozy.example.yaml`, `docs/rabbitmq.md`. A stack rolled back to a version without the consumer still leaves the queue: delete it then.

## 2026-12-14, [Tech] Locate folders in owned drives by directory ID

- Decision: Index the roots of all active directory drives owned by the instance from their sharing rules. `DriveIDsContaining` matches the folder and its ancestors by ID, even when there are no owned drives. Distinguish a missing folder, a missing ancestor, trash, and a malformed drive rule or type. Cache only ancestry verified to the root, sharing common suffixes within one single-goroutine batch. Discard the cache after the batch or a mutation, and load a fresh resolver to recheck placement before mutating.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: A replacement folder at the same path is not the previous root. A truncated drive list, trash, or a failed lookup must not classify a folder as outside all drives. Reusing verified ancestry avoids repeated reads of common parent folders, but the batch cache does not track concurrent changes.
- Scope: `model/sharing` folder placement only, not membership permissions or the access resolver.

## 2026-12-14, [Architecture] Member list rounds are batched with a window key and an `@in` trigger

- Decision: a change to the members of a sharing sets a Redis key per sharing with `SetNX` and a 3 second TTL. Only the call that sets it schedules an `@in` trigger, which runs a `share-members` job that reads the current sharing and sends the list. There is no batched job in the scheduler.
- Decided by: Anton Shepilov (author), in an agent session on 2026-12-14, [ADR 018](adr/018-adr-sharing-member-list-batch.md) and [review comment](https://github.com/linagora/cozy-stack/pull/5145#discussion_r4787554744).
- Why: the member list is the only user today. The drive activity digest and the drive usage report already batch this way, and an `@in` trigger is removed with its instance and goes through the existing poll.
- Scope: `model/sharing` (`NotifyRecipients`), `worker/share`, `model/job` (`@in` triggers with an unknown worker).

## 2026-12-14, [Architecture] Member lists carry the sharing revision, and recipients ignore older ones

- Decision: each member list carries the revision number of the owner's sharing it was read from, and the recipient ignores a list older than the last one it applied. Rounds of a sharing are not locked. ADR 018 holds this rule, and ADR 014 links to it.
- Decided by: Anton Shepilov (author), in an agent session on 2026-12-14, [ADR 018](adr/018-adr-sharing-member-list-batch.md) and [review comment](https://github.com/linagora/cozy-stack/pull/5145#discussion_r4787524008).
- Why: `pkg/lock` cannot try a lock without waiting, and a `ReadWrite` lock expires after 20 seconds, which a round to 100 recipients can take. With the revision, overlapping rounds and late retries cannot put an older list back.
- Scope: `model/sharing` (`NotifyRecipients` and the update of the member list on the recipient).

## 2026-12-14, [Architecture] A failed member list delivery is retried for its recipient only

- Decision: when a recipient fails, the round pushes a `share-members` job for that recipient only, which reloads the sharing and sends the current list. The worker has `MaxExecCount: 3`; a round does not fail when a recipient fails, and answers that will not change on a retry are not retried.
- Decided by: Anton Shepilov (author), in an agent session on 2026-12-14, [ADR 018](adr/018-adr-sharing-member-list-batch.md) and [review comment](https://github.com/linagora/cozy-stack/pull/5145#discussion_r4787524025).
- Why: retrying the whole round repeats the requests to every recipient for one failure, and the job system already keeps the count of tries.
- Scope: `worker/share` (`share-members`), `model/sharing`.

## 2026-12-15, [Tech] Clients cannot remove an owned drive's root reference

- Decision: Both relationship DELETE routes reject removal of a stored sharing reference from the directory or file named as the root of an active drive owned by the instance. Check both ID variants when the reverse route removes both. Keep the existing provisioned-drive protection for stored references, including inactive provisioned roots, and do not look up sharings for absent references.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: Removing the root reference can hide the drive from consumers of the referenced-by view while leaving its sharing rule intact. This check prevents client removal; it does not repair missing references.
- Scope: `web/files` relationship deletion only, not creation, internal cleanup, rename, move, trash, or the access resolver.

## 2026-12-15, [Tech] Classify pointers by drive placement only

- Decision: Distinguish personal space from owned directory drives by ancestry. Exclude trash and single-file drive roots. Do not support pointers in legacy Cozy-to-Cozy replication.
- Decided by: the project owner in the 2026-12-15 discussion following Anton Shepilov's feedback.
- Why: A legacy sharing does not change the placement of a local pointer. Its sharing references and replication history are not needed to determine its scope.
- Scope: `model/pointer` placement only, not ownership or authorization. Before enabling pointer writes, exclude pointers from initial and incremental Cozy-to-Cozy replication. This does not disable Docs synchronization or Shared Drives.

## 2026-12-15, [Tech] Find live pointer candidates by external document ID

- Decision: Reserve the files index on `metadata.externalId` and `_id` against client changes even before creation. Query first; on `no_usable_index`, define it and retry the page immediately. If Mango still reports `no_usable_index`, wait 100 ms for index visibility and retry the page one last time. Page after the last file ID so deleting that row cannot skip the next one. Return all live matches for the exact document ID, MIME type and explicit personal or drive scope. Skip copies marked `externalCopyOf`. Discard partial results on error and identify the file if its ancestry cannot be resolved.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: A document can appear in several drives. Neither the first match nor the first page necessarily contains the file a command targets.
- Scope: `model/pointer` lookup only. Metadata is not trusted proof of identity. A writer must also check the specific drive, restore candidates and authorization before acting.

## 2026-12-16, [Product] Search does not show the shortcuts of the sharings

- Decision: the search index leaves out the shortcuts of the sharings, those with `metadata.sharing.status` (`isSharingShortcut` of cozy-client): the shortcut of an accepted drive and that of a sharing not accepted yet. A shortcut made by the user stays.
- Decided by: Anton Shepilov (author)
- Why: the search finds an accepted drive itself, its folder or its file, which opens in the drive, so its shortcut was a second hit. The shortcut of a sharing not accepted yet left Drive for the preview page of the sharer's instance; Drive lists these sharings in its sharings view, and already hides their shortcuts from the recents and the folder picker. The shortcuts already indexed leave the index at the next `cozy-stack search reset` of their instance.
- Limit: a drive is found through the scope docs that the owner's index job writes, so a drive whose owner has no search, on another stack cluster or with search not enabled, is no longer found by its name. Its files were never found; the gap closes as search is enabled for the owners. Keeping its shortcut when its drive has no scope doc needs a new field of the index and a check at query time ([review comment](https://github.com/linagora/cozy-stack/pull/5654#discussion_r4944588269)).
- Scope: `model/search` (`bulkActions`), `POST /files/search`.

## 2026-12-15, [Product] The text of the files is indexed behind the `search.content.enabled` flag

- Decision: the `search-index` job pushes the `search-index-content` jobs, and these jobs write a text, only for an instance whose `search.content.enabled` feature flag is on, from the instance or its context. The flag is off by default. Once it is on, the text of a file is indexed when the file changes, and `cozy-stack search reset` indexes the text of all the files. Turning it off stops the indexing and keeps the texts already written. Both jobs read the flag with `feature.EnabledStrict`: a source of the flags that cannot be read fails the job, which is retried, and the `search-index` job keeps its checkpoint, so the names wait for that source too.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-15.
- Why: the content search of ADR 015 is rolled out instance by instance, or context by context, and the extraction costs CPU on the stacks.
- Scope: `model/search` (`Index`, `IndexContent`), the `search-index-content` worker.

## 2026-12-15, [Tech] The content jobs run without a lock and write over the version of the doc they read

- Decision: the `search-index-content` jobs of an instance run in parallel, with no lock. A job reads the `content_md5` of its files with their `_seq_no` and `_primary_term` in one `_mget`, and writes each text with `if_seq_no` and `if_primary_term`. A conflict drops the text: the `search-index` job that changed the doc has pushed another content job if the text is stale. With the flag on, the `search-index` job sends its file updates with `detect_noop: false`, so that every change of a file gives its doc a new version, even when no indexed field changes (a new version with the same `updated_at`, a tag, an antivirus status). This replaces the lock per instance of the ADR 015 notes.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: a long-operation lock waits 20 s, then fails. A backfill pushes one content job per 500 files, which would wait on the lock of their instance, fail 3 times, and be dropped. Without a lock, an old text is still never written last.
- Scope: `model/search` (`bulkActions`, `IndexContent`). The jobs of a large backfill can take all the workers of a stack (`jobs.workers.search-index-content.concurrency`). A change of a file that touches no indexed field now rewrites its doc, text included (130 ms for 1 MB of text).

## 2026-12-15, [Tech] A content job clears the texts it wrote for an instance being destroyed

- Decision: before it starts, and after its writes, a `search-index-content` job reads the instance. If the instance is being destroyed, is gone, or has another id, the job clears the text of its files (an update with `null`, without upsert).
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: the purge of a destroyed instance (`_delete_by_query` with `conflicts=proceed`) skips the docs updated while it runs, and the text of a deleted user must not stay. Names left behind were already tolerated. This replaces the second purge planned by the ADR 015 notes.
- Scope: `model/search` (`IndexContent`); a destroy that fails and is retried leaves the texts written meanwhile cleared, until the files change or the instance is reset.

## 2026-12-15, [Tech] The language of a text is detected with whatlanggo, and Cyrillic is Russian by default

- Decision: `whatlanggo` (MIT, pure Go) reads the first 16 KB of a text. A reliable language of `contentLangs` is kept and another reliable one goes to `und`; a text that is not reliable goes to `ru` if it is in Cyrillic, to `und` otherwise.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: measured with `whatlanggo` 1.0.1: sentences in French, English, Spanish, German and Italian get a confidence of 1.0, short Latin texts like "Invoice 2026-114" 0.2 to 0.3. Russian sentences get 0.07 to 0.60, and a Russian title is taken for Bulgarian, while Ukrainian and Bulgarian sentences get 1.0. Its last commit is from 2023: the detection is a pure function, kept behind `detectLang`.
- Scope: `model/search` (`detectLang`), `go.mod`.

## 2026-12-04, [Architecture] Proposed owner-side batch for local drive auto-accepts

- Decision: [ADR 014](adr/014-adr-same-stack-drive-auto-accept.md) proposes that the owner accepts the trusted drive members of its own stack in one batch, one at a time and without HTTP for the invitation and the answer.
- Decided by: proposed by Anton Shepilov in an agent session on 2026-12-04, pending maintainer review.
- Why: adding a group makes every trusted member answer at once on the same owner document, and each answer sends the member list to all the others.
- Scope: drive invitations in `model/sharing`, `SendInvitations`, `sendAnswer`, `ProcessAnswer`, and the member list sent to recipients (`UpdateRecipients`). A limit on parallel invitations to other stacks is left out.

## 2026-12-14, [Tech] The actor of a request reads the owner's name when it is needed

- Decision: the actor of a request made with a token of the instance owner gets its display name (the public name of the settings, or the domain) the first time `Actor.DisplayName` is called, not when the permissions are resolved.
- Decided by: agent (Twake Hotspot finding 13 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: every request made with a token of the instance owner read `io.cozy.settings.instance` for a name that only the trash of a file or a folder writes.
- Scope: `web/middlewares` (`Actor`), `web/files` (`setTrashCozyMetadata`).

## 2026-12-14, [Tech] A reused token exchange client is written once

- Decision: the token exchange writes the OAuth client for its OIDC session only when the session id or `pending` changes, so a reused client is written once, for `last_refreshed_at`; a failure of that write is logged and the exchange still answers 200, as in the refresh token flow, except a conflict: the client was then deleted by a back-channel logout, and the exchange fails.
- Decided by: agent ([#5583](https://github.com/linagora/cozy-stack/issues/5583)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the first write stored an identical document under a new revision on every exchange, under the locks of the session and the client; it was also the only write whose failure turned a reuse into a 503.
- Scope: `web/auth` (`bindTokenExchangeOIDCSession`), `POST /auth/token_exchange`.

## 2026-12-11, [Product] A sharing shortcut in a name conflict renumbers a trailing number in brackets

- Decision: when the name of a sharing shortcut is already taken, the stack picks the free name with `conflictName`, which keeps the `.url` extension and reads a trailing number in brackets as a counter: a second drive called `Budget (2024)` gets the shortcut `Budget (2025).url`, not `Budget (2024) (2).url`.
- Decided by: Erwan Guyader, answering a [review comment](https://github.com/linagora/cozy-stack/pull/5614#discussion_r4888940674) by Anton Shepilov on 2026-12-11.
- Why: file copies and sync conflicts already follow this rule (`vfs.ConflictName`, `conflictName`), where the renumbering is wanted; the case needs a conflict on a title that ends with a number in brackets, and a name generator of its own for shortcuts is not worth it.
- Scope: `createShortcutFile` in `model/sharing`, the shortcuts of shared drives and of Cozy-to-Cozy sharings, and the folder names that clients such as Desktop derive from them.

## 2026-12-14, [Tech] The intent inlined in its service page has no permissions link

- Decision: the intent that the page of its service inlines (`<script id="cozy-intent">`) keeps the `self` link but not the `permissions` link of the client app. `POST /intents` and `GET /intents/:id` keep both, as `docs/intents.md` documents them.
- Decided by: agent (Twake Hotspot finding 12 of the scenario `intent-session`), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the link costs a `_find` on `io.cozy.permissions` at each serialization, and cozy-interapp reads only the attributes of the inlined intent. Dropping it from the REST answers too would save the other `_find`, but it changes a documented API: that is left to the maintainers.
- Scope: `web/intents` (`NewInlinedAPIIntent`), `web/apps` (the intent of a service page).

## 2026-12-16, [Tech] The Redis scheduler skips the @in triggers of an unknown worker for a day

- Decision: a one-shot trigger whose worker the stack does not know is skipped and stays in Redis, so that another stack takes it 10 seconds later. It is dropped, with a warning, once it is more than a day late (`maxPastTriggerTime`). [ADR 018](adr/018-adr-sharing-member-list-batch.md) is updated.
- Decided by: Anton Shepilov (author), from a [review comment](https://github.com/linagora/cozy-stack/pull/5657).
- Why: the stacks of a cluster share the scheduler keys. While a release with a new worker rolls out, a stack not upgraded yet would delete the triggers that the new stacks make, and lose their jobs. Skipping alone would keep what a rollback leaves forever.
- Scope: `model/job` (`redisScheduler.PollScheduler`).

## 2026-12-16, [Product] The organization instance keeps its disk quota when the organization's plan changes

- Decision: `domain.subscription.changed` gives the organization instance the plan's feature sets but not its disk quota, unless the plan has no quota (`-1`), which also applies to the organization instance. The Cloudery sets that quota to the size of the organization's storage pool, through the admin API.
- Decided by: Khaled FERJANI, on 2026-12-16.
- Why: the organization instance holds the organization drives, which share the organization's pool, the plan's storage per seat times its seats. The plan's quota is the storage of one seat.
- Scope: `pkg/rabbitmq` (`DomainSubscriptionChangedHandler`).

## 2026-12-10, [Product] One request gives the size and recipient count of each organization drive

- Decision: `GET /sharings/drives/sizes` lists the organization drives the instance owns, the biggest first, with the size of their files and the number of recipients who are not revoked, as `io.cozy.sharings.sizes`. A drive whose root was deleted or trashed is left out of the list; any other error fails the request.
- Decided by: Khaled FERJANI, on 2026-12-10.
- Why: the admin panel's storage page lists an organization's biggest organization drives; with `GET /sharings/drives` and `GET /files/:dir-id/size` it would make one request per drive.
- Scope: `web/sharings` (`ListOrgDriveSizes`), `docs/shared-drives.md`.

## 2026-12-16, [Tech] A retried job purges a destroyed instance from search, and runs again after the content jobs

- Decision: `Destroy` pushes a `search-purge` job on the global prefixer, run up to 3 times (retried 1 min, then 2 min later), and adds an `@in` trigger that pushes the same job 10 min after the timeout of the content jobs (1 h 10 min by default). The job deletes the files of the instance by its id (`owner_uid`), and the files indexed before `owner_uid` by domain; it deletes the scope docs by domain only when the domain has no instance or the same one. When the job cannot be scheduled, `Destroy` purges inline as before. A failure never blocks the deletion. This replaces "Search purges a deleted instance after its databases, without retry" (2026-11-27).
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-16 ([#5642](https://github.com/linagora/cozy-stack/issues/5642)).
- Why: a failed purge left the names of the files of a deleted user in the index. A content job can write a text after the first purge: it runs up to its 1 h timeout, and its own clear can fail. The id of an instance is new at each creation, so a late run never deletes the files of a new instance with the same domain; the scope docs only have the domain, hence the check.
- Scope: `model/search/purge`, `model/instance/lifecycle` (`Destroy`), the `search-purge` worker, the Redis keys of the global jobs and triggers (`dbKey`), `cozy-stack fix redis`. The late trigger is stored in `global/io-cozy-triggers`: the Redis scheduler keeps it across restarts, the in-memory one (development) loses it. With `jobs.allowlist`, `search-purge` must be in the list, or the purge never runs. The scope docs of a destroyed instance stay when its domain is reused before a purge deletes them; the path check drops their hits.

## 2026-12-16, [Product] Search looks in the text of the files when the content flag is on for the caller

- Decision: `POST /files/search` adds the clauses of ADR 015 on the text of the files, and their snippets, only when `search.content.enabled` is on for the instance of the caller (`feature.EnabledStrict`, an error taken as off). The text clauses take the first 32 terms of the query, and their prefix clause is left out when the last term has fewer than 3 letters or digits. A page with the text has at most 20 hits. Without the flag, the index job clears the text of a changed file. `rankingVersion` is 2, and the cursor is also bound to the flag.
- Decided by: Anton Shepilov (author)
- Why: turning the flag off stops the indexing and keeps the texts (entry of 2026-12-15); with this, it also stops showing them. A caller whose instance has no texts pays nothing for the content clauses. A flag that cannot be read gives a search on the names rather than an error, with the same resolver as the index jobs. The texts of a drive are searched when the flag of the caller is on, and found when the flag of its owner indexed them: no content job updates the text of a file changed while the flag of its owner is off, so it is cleared rather than found by old words; the texts of the other files stay. 32 terms keep a query under the 1,024 clauses of OpenSearch, and 20 hits keep the highlighting of large texts under 2 s (ADR 015).
- Scope: `model/search` (`Search`, `buildQuery`), `POST /files/search`.

## 2026-12-16, [Architecture] Search returns the snippet of a text as plain text with UTF-16 ranges

- Decision: a hit of `POST /files/search` found by its text has `meta.highlights`: one `{"field": "content", "text", "ranges"}`, with a snippet of about 150 characters, at most 300 UTF-16 code units, and the matched words as `[start, length]` in UTF-16 code units. A hit gets a snippet only when a text clause matched (`matched_queries`), and the snippet of the field that marks the most words. `pkg/jsonapi` sends the meta of an object that implements `Highlighted`.
- Decided by: Anton Shepilov (author), answering the open question of ADR 015 on the highlights.
- Why: no HTML built from the text of a user file leaves the stack, as the first version of ADR 008 asked; the UI marks the ranges itself, and JavaScript strings count in UTF-16 units. Drive already marks the matches in the names on its side. The meta keeps the snippet out of the attributes of the file.
- Scope: `POST /files/search`, `pkg/jsonapi` (`Meta.Highlights`), `web/files` (`apiSearchHit`).

## 2026-12-16, [Tech] A recipient forgets the member list revision when the owner moves

- Decision: when a recipient learns that the owner of a sharing moved, from the move notification (`ChangeOwnerAddress`) or from a 410 or a redirect of the owner's Cozy (`RefreshToken`), it resets the revision of the last member list it applied, so it applies the next list whatever its revision. A sharing request (`PutSharing`) cannot set this revision either.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: a move imports the owner's sharing as a new document, so its revision starts again from 1. Without the reset, the recipient would ignore the lists of the moved owner until the revision catches up.
- Limit: a list sent by the new instance before the move notification is handled is ignored; the next change sends it again.
- Scope: `model/sharing` (`ChangeOwnerAddress`, `RefreshToken`, `UpdateRecipients`), `web/sharings` (`PutSharing`).

## 2026-12-16, [Tech] The member list window uses the cache storage

- Decision: the window of [ADR 018](adr/018-adr-sharing-member-list-batch.md) is a key of the cache storage, set with `SetNX`, which now tells whether it set the key. Without Redis, the in-memory cache holds it, and its `SetNX` now replaces an expired key.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: the cache storage already falls back to memory, which the ADR asks for when there is no Redis. A key lost by the cache only adds a round.
- Scope: `pkg/cache` (`SetNX`), `model/sharing` (`NotifyRecipients`).

## 2026-12-16, [Tech] A member list round saves a refreshed token as before

- Decision: the round refreshes the tokens one at a time, and saves them as the other callers of `RefreshToken` do: on a conflict, the new token is used for the request but not saved. It does not reload the sharing to save it, as ADR 018 describes.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: the next request refreshes the token again, and a revoked member never gets credentials back, as nothing is saved. Reloading would add a path that only the round uses.
- Scope: `model/sharing` (`SendMembers`).

## 2026-12-16, [Architecture] ADR 015, the search in the content of files, is accepted

- Decision: ADR 015 moves from Proposed to Accepted. Its question on the highlights is answered in its decision, as built in #5670; the other questions stay open.
- Decided by: Anton Shepilov, on 2026-12-16.
- Why: the first iteration is on master: the text extraction and its jobs (#5580, #5641), the query with its snippets (#5670) and the purge of a destroyed instance (#5669). The open questions on the limits, the pace of the first indexing and the PDF extraction need measures on real files, in a DEV trial.
- Scope: `docs/adr/015-adr-file-content-search.md`.
