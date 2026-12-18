## 2026-12-18, [Tech] Keep directory storage after a sharing-index failure

- Decision: When the recipient's classic replication creates an Afero directory, remove its new path on error only if the Files bulk write is known not to have been sent or CouchDB directly reported a missing Files database. Keep the path on an uncertain Files outcome or a later sharing-index error, and return the original error. Do not follow redirects on this create.
- Why: Losing a response or failing to update the separate sharing index does not undo a Files write. Removing the physical path could leave a visible folder without storage. The bulk helper does not check individual results, so the retained directory may also be unindexed and block a later create at the same path.
- Scope: Only the replicated Afero directory create changes. This does not decide whether an uncertain write committed, adopt an existing directory, complete a partially applied batch, or change object storage.
