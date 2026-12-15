## 2026-12-15, [Tech] Reject reserved file IDs during item validation

- Decision: Reject a trimmed `fileId` starting with `_` as an invalid item before lookup.
- Decided by: the project owner following [Anton Shepilov's review](https://github.com/linagora/cozy-stack/pull/5644#discussion_r4932489041).
- Why: CouchDB document lookup rejects these IDs permanently. Retrying the batch cannot fix the item.
- Scope: `model/pointer` command validation. A lookup miss does not prove removal, since a trashed file is also ineligible.
