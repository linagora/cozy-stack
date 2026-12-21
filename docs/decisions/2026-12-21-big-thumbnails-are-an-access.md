## 2026-12-21, [Product] A big thumbnail served counts as accessed

- Decision: in the capture of the Drive activity, a `medium` or `large` thumbnail counts as an access to its file, by the person who asked for the listing or the file; a `tiny` or `small` one never does.
- Decided by: JF-Cozy, in an agent session on 2026-12-21.
- Why: the viewers show an image, and a PDF on a small screen, by its big thumbnail and not by its content, while the lists ask only for the small ones.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 1, `web/files/reads.go`. An app that shows `medium` or `large` thumbnails in a grid would count each of them.
