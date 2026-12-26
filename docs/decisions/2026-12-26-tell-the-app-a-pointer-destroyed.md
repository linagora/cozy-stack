## 2026-12-26, [Product] Tell the app of a pointer destroyed from the trash

- Decision: a person who destroys a pointer (`DELETE /files/trash/:id`, or `permanent_delete` in a `PATCH` of the files, one or a batch, or of a drive, which is how Drive destroys) publishes `com.twake.drive.file.destroyed.v1`, with the fields of a trashed event and `updated_at` the time of the gesture, for a pointer that holds the identity of a document, when `pointers.senders` is set, as for the trash of a folder. The event is made before the file goes, and pushed once the destruction succeeded.
- Decided by: agent (cozy-stack pointer session), to be confirmed by Crash-- (CTO), 2026-12-26.
- Why: the side service reads the event. It does nothing with it today, as a destruction in Drive is a plain trash in Docs, done when the pointer went to the trash; the route lets the app act on it later without a change of the stack.
- Limits: the destruction of a folder, the emptying of the trash and the cleaning of an old trash publish nothing for the pointers they destroy. A copy still waiting for its document is not told.
- Scope: `web/files` (the route) and `model/pointer` (the event).
