## 2026-12-16, [Product] What counts as an access in a shared drive

- Decision: a folder listed in a shared drive counts as an access to the root of the drive. The reads of an OAuth client of the `desktop` kind count neither as an access nor as a download.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16.
- Why: Drive calls the same route for each folder of the breadcrumb, so the folder of the request is not always the one the person opened. A client that synchronizes a drive downloads every file, which nobody asked for.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 1, the capture of the reads.
