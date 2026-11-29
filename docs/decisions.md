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

## 2026-12-01, [Product] Contact suggestions search the databases when the calendar side service finds nobody

- Decision: `GET /contacts/suggest` searches people in the databases also when the calendar side service answers an empty list, and not only when the call fails.
- Decided by: Anton Shepilov, in an agent session on 2026-12-01
- Why: the service answers an empty list for a user whose domain it does not know ([twake-calendar-side-service#1671](https://github.com/linagora/twake-calendar-side-service/issues/1671)), so nobody could be found; the cost is a scan of the contacts for a text that matches no one.
- Scope: `model/sharing/suggest.go`, ADR 005.

## 2026-12-01, [Architecture] A move into a shared drive carries the members of that drive

- Decision: a `moved` file event into another shared drive the instance owns carries `drive_members` and `drive_members_at`, the members of the drive entered as `sharing.drive.state` names them. Read once per drive for a folder move. No cap on their number for now.
- Decided by: Crash-- (CTO)
- Why: a consumer that gives the file to the members of the drive (Docs and its side service) learns them at once. Asking `drive.sharing.describe` after the move left a member of both drives without the document for a moment, and sent her a second sharing e-mail, when the drive entered held no other document.
- Scope: `model/driveevents` (file events), `model/sharing` (the member list). An event without these fields leaves the consumer to its asynchronous read.

## 2026-12-02, [Architecture] A file event says who made the write

- Decision: `by` names the owner, a member, a link or another token, from the token of the request, on a file and on the folder it goes with (move, trash, new drive). Nothing is assumed: a write that names nobody is nobody's. The event of a creation brings back the proof of the command that asked for it.
- Decided by: agent (orchestrator), to be confirmed by Crash-- (CTO)
- Why: a consumer that acts for a person needs to be told who, and which write it asked for.
- Scope: `model/vfs` (in memory, never stored), `model/driveevents`, `web/files`, `web/sharings`.

## 2026-11-29, [Architecture] A batch of pointer commands runs its instances in parallel, in order within each

- Decision: `Handle` groups the items of a `drive.pointer.batch` by instance (the domain `GetInstance` resolves, aliases included) and applies up to `workers` groups at once, each one item after the other in the order of the batch. `workers` is set on the `stack.drive.pointers` queue and defaults to 1. It is raised only with `jobs.workers.drive-events.concurrency` set to the same number. A batch never reaches an instance by two paths.
- Decided by: agent ([Crash--/cozy-stack#12](https://github.com/Crash--/cozy-stack/pull/12)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: the queue has one active consumer and waited on CouchDB one item at a time (99 items in about 7 s); two items of one instance can touch one file under two externalIds, or the same pointer with the same asOf, or race on a name in a folder, and only their order tells which one wins. A default of 1 keeps the current behaviour until a deployment sets both numbers, since `drive-events` falls behind otherwise.
- Scope: `model/pointer` (`Handle`, `byInstance`), the `workers` field of a RabbitMQ queue in the config, the `drive-events` worker.
