## 2026-12-18, [Tech] Keep pointer type on metadata rename

- Decision: Refuse a server-owned pointer rename when the extension changes to one recognized as a different MIME type. A missing or unrecognized extension (for example, `Plan v1.2`) does not imply a new type. Keep the stored type and class on allowed metadata edits. Ordinary files keep their existing behavior.
- Why: Retyping changes the app that opens the document. The protected pointer record, not app metadata, determines when this rule applies.
- Scope: metadata updates only, not named-copy validation.
