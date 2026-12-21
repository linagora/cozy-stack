## 2026-12-16, [Product] The reads of the desktop client are not captured

- Decision: the reads made by an OAuth client of the `desktop` kind give no event in the capture of the Drive activity, on the stack of the owner as on another one.
- Decided by: JF-Cozy, in an agent session on 2026-12-16.
- Why: a client that synchronizes a shared drive downloads all its files, which nobody asked for.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 1, `web/files/reads.go`, and the header that the shared drive proxy sends to another stack (`web/sharings/drives.go`).
