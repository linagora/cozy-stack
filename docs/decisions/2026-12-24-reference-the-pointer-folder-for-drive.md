## 2026-12-24, [UI] The folder of the pointers carries the reference of its app

- Decision: The folder the stack binds for the pointers of an app gets the reference `io.cozy.apps/<slug>`, at its creation, and a folder bound before gets it at the next ensure. The binding in `io.cozy.pointers.folders` stays the only source of the placement: the stack never reads that reference to find or trust a folder. This replaces the part of [Bind personal pointer folders](2026-12-17-bind-personal-pointer-folders.md) that kept the folder out of public references.
- Decided by: Crash-- (CTO), 2026-12-24.
- Why: Drive shows a folder referenced by `io.cozy.apps/<slug>`, whose installed app declares `magic_folder`, as the folder of that app (linagora/twake-drive#4760), as for Photos.
- Scope: `model/pointer/folder.go`. A client that puts the same reference on another folder only changes how Drive shows it: the pointers keep going to the bound folder. A link or a sharing that selects files by this reference exposes the folder, and the stack then refuses to write in it.
