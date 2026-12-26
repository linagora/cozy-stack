## 2026-12-26, [Product] Tell the app of each pointer of a folder trashed or restored

- Decision: when a person puts a folder in the trash, or takes it out, the stack publishes `com.twake.drive.file.trashed.v1` or `com.twake.drive.file.restored.v1` for each pointer under it, as for a pointer trashed or restored alone. The same `pointer-folder-moves` job as for a folder that changed drive ([decision](2026-12-26-tell-the-pointers-of-a-folder-that-changed-drive.md)) reads the tree of the folder, 100 documents per job, and tells each pointer that holds the identity of a document and is in the trash (or out of it) when the job reads it. The event names the person of the gesture, and `updated_at` is its time; a retry sends the same events under the same IDs. It needs `pointers.senders`, not `pointers.commands`, as the trash of one pointer.
- Decided by: agent (cozy-stack pointer session), to be confirmed by Crash-- (CTO), 2026-12-26.
- Why: the app puts the document in its trash when the pointer goes to the trash, and the person trashes pointers with their folder as often as alone.
- Limits:
  - A folder trashed then restored before its jobs run tells only the restore: each pointer is out of the trash when the first job reads it. A folder trashed then destroyed before its job runs tells nothing.
  - With `pointers.senders` set, every folder trashed or restored pushes a job that reads its tree, with pointers in it or not.
  - A copy still waiting for its document under the folder is not told, as it is not renamed or moved either.
  - The destruction of a folder, the emptying of the trash and the cleaning of an old trash publish nothing for the pointers they destroy.
- Scope: `model/pointer` (the capture of the folder and the job).
