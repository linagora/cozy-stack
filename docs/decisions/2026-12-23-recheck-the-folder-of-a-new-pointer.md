## 2026-12-23, [Tech] Recheck the folder of a new personal pointer before the write

- Decision: Right before it writes a new personal pointer, the stack checks again that the folder `EnsureFolder` returned is private (not shared, not a drive, not exposed by a link, not in the trash). Otherwise the command fails for a reason that may pass, and its next delivery binds a private folder. A share or a move made between that check and the write can still show the title of the new pointer there.
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after the reviews of [#5747](https://github.com/linagora/cozy-stack/pull/5747); Crash-- (CTO) and Christophe Thiriot confirm or reject it.
- Why: the folder can be shared or moved after `EnsureFolder` returns. Seeing a title is not access to the document: Docs checks it at each open, as [ADR 012](../adr/012-adr-external-document-pointers.md) says. Closing the window would need the VFS to hold a lock that the sharing routes take too.
- Scope: personal pointer creation in `model/pointer`.
