## 2026-12-23, [Tech] Adopt the legacy pointers with an admin fixer

- Decision: An admin fixer gives the server-owned `pointer` identity to the files of a pointer mime type that the side service created (its name in `cozyMetadata.createdByApp`) with a `metadata.externalId` only, as [#5464](https://github.com/linagora/cozy-stack/pull/5464) wrote them on the dev stacks. The stack never takes a `metadata.externalId` as an identity on its own.
- Decided by: Crash-- (CTO), 2026-12-24, with the reuse of the existing `Docs` folder of #5464 as the folder of docsng (`bind=docsng`).
- Why: a client can write `metadata.externalId`; recognizing it at each lookup would let it name the pointer of any document. Without the fixer, the pointer commands would create a second pointer next to each legacy one.
- Scope: `model/pointer` and the admin API. Reusing the existing folder avoids a `Docs (1)` next to it. Run once per instance before turning `pointers.commands` on. The metadata stays, as the current Drive opens a pointer by it.
