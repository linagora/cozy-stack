## 2026-12-24, [Tech] The legacy fixer adopts only the pointers of the folder of the app

- Decision: proposed, not decided yet. The `legacy-pointers` fixer adopts only the files in the folder at the root named after the `magic_folder` of the webapp it binds, private, where the stack of #5464 wrote the pointers by path (`/Docs`), with the mime type and the `createdByApp` of the side service. A file moved elsewhere, or received in a sharing, is left. That folder is then bound, also on a second run.
- Decided by: not decided yet. The prudent default asked by Crash-- (CTO) while he answers R1 of Christophe Thiriot's second review of [#5751](https://github.com/linagora/cozy-stack/pull/5751); confirmed or replaced by Crash-- (CTO).
- Why: `createdByApp` tells who created a file, not that its `externalId` still names the document it was created for; a received sharing can carry both. The folder the side service wrote to narrows what is adopted to what it placed.
- Scope: `model/pointer/legacy.go` and the fixer. #5464 made that folder by path, without a reference to the app: the reference is not a criterion.
