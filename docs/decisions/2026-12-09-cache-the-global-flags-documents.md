## 2026-12-09, [Tech] The global flags documents are cached for one minute

- Decision: `GetFlags`, `Enabled` and `EnabledStrict` read the flags documents of a context and the default flags of the global database through the stack cache for one minute, a missing document included; a read only fills an empty entry (`SetNX`), and the admin API stores the copy it reads back after each write, under a lock per document, so neither a read that started before the write nor an older refresh can bring the old one back. `EnabledFresh` and `NewFreshFlagResolver` read CouchDB as before.
- Decided by: agent ([#5581](https://github.com/linagora/cozy-stack/issues/5581)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: these documents only change when an operator edits them, but each page of an app read both, usually a 404: 12 global GETs per Drive intent opened. A document written directly in CouchDB, or through another node without Redis, shows after at most one minute.
- Scope: `model/feature`, `web/instances` (`PATCH /instances/feature/contexts/:context`, `PATCH /instances/feature/defaults`).
