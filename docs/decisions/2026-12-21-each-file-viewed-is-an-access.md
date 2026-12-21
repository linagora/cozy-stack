## 2026-12-21, [Product] Each file viewed counts as accessed

- Decision: in the capture of the Drive activity, "accessed" counts each access to a file, viewed or opened, and not only the opening of a note or of a document in its editor. The accesses and the downloads made with the flagship app count as those of a browser.
- Decided by: JF-Cozy, in an agent session on 2026-12-21.
- Why: the simplest rule, with no exception per kind of file or client. The flagship app reads the content of a shared drive only when the person opens or downloads a file: to look at again if it starts to synchronize contents in the background.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 1, `web/files/reads.go`.
