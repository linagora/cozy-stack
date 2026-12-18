## 2026-12-18, [Tech] Keep pointer type on metadata rename

- Decision: Refuse an extension change that would change the MIME type of a server-owned pointer. Keep its stored type and class on allowed metadata edits. Ordinary files keep their existing behavior.
- Why: Retyping changes the app that opens the document. The protected pointer record, not app metadata, determines when this rule applies.
- Scope: metadata updates only, not named-copy validation.
