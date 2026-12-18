## 2026-12-18, [Tech] Keep directory storage after a sharing-index failure

- Decision: When the recipient's classic replication writes a new directory through the sharing indexer, Afero keeps the physical directory if the files bulk request returned success and the subsequent sharing-index update failed. Replication still returns the original error.
- Why: Failure of the separate sharing-index update does not undo the files write. Removing the physical directory can leave a visible folder without usable storage. The files bulk helper does not check individual results, so keeping the path can also leave an unindexed directory that blocks a later create at the same path.
- Scope: Only the rollback of this mkdir changes. This does not resolve a lost response to the first write, adopt an existing directory, complete a partially applied batch, or change object storage.
