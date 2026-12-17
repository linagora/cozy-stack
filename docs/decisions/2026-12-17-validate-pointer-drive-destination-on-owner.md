## 2026-12-17, [Tech] Validate the exact pointer destination on the drive owner

- Decision: On the owning instance, check the named active directory drive, its exact root ID and the destination's live parent chain up to the VFS root. Use a trusted recipient instance, not a command's member host. Require an unambiguous ready member of the named drive and effective write access at the exact folder. Active additive grants on the verified chain count, including enclosing drives and classic folder shares. They never replace named drive membership or synchronize classic sharing permissions to Docs. Fail closed on an invalid or unresolved destination; never choose personal space instead.
- Decided by: agent, with placement policy confirmed by doubleface during the review of #5692.
- Why: A member's shortcut, a matching path or a write grant to a different drive cannot prove the named destination or the member's current rights there.
- Scope: Internal read-only Stack check in `model/pointer`. It does not resolve a remote identity, reserve a write, publish a member list or decide access in Docs. Transport and the member-list contract remain open.
