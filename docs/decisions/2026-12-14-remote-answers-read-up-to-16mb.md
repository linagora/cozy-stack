## 2026-12-14, [Tech] The JSON answers of another Cozy are read up to 16 MB

- Decision: the sharing code and `request.ReadJSON` decode at most 16 MB (`request.MaxJSONBody`) of a JSON answer from another server, and the drained body of a public key upload too; a longer answer fails as a truncated JSON. The per-request deadlines that the advisory also lists, for the keep-alive client that has no timeout, are left for a follow-up.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-10 (GHSA-8q7v-2hjv-rjr9).
- Why: a member can give any server as its Cozy, and its 2xx answers were decoded with no bound, so an endless body filled the memory; 16 MB is above the 8 MB that CouchDB accepts for a document and far above a `_revs_diff` answer for a batch of 400 documents.
- Scope: `client/request` (`ReadJSON`), `model/sharing` (every decode of an answer from a member). File contents streamed from a member are not bounded by this.
