## 2026-12-17, [Tech] Validate the exact pointer destination on the drive owner

- Decision: On the owning instance, check the named active directory drive, its exact root ID and the destination's live parent chain up to the VFS root. Use a trusted recipient instance, not a command's member host. Require an unambiguous ready member of the named drive and Stack write access there or through an active nested directory drive on that chain. Do not count scopes above the named root or classic shares. Fail closed on an invalid or unresolved destination; never choose personal space instead.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing #5660.
- Why: A member's shortcut, a matching path or a write grant to a different drive cannot prove the named destination or the member's current rights there.
- Scope: Internal read-only Stack check in `model/pointer` (B03). It does not resolve a remote identity, reserve a write, publish a member list or decide access in Docs. Transport and the member-list contract remain open.
