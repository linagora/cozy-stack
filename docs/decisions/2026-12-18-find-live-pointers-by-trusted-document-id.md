## 2026-12-18, [Tech] Find live pointers by trusted document ID

- Decision: when looking up write candidates by document ID without a file ID, use only server-owned pointer identity, return all eligible live matches in the requested scope, and do not treat a miss as a reason to create a file.
- Decided by: Christophe, project discussion, 2026-12-18.
- Why: an ordinary file can have metadata with the same document ID; multiple real pointers can also refer to the same document.
- Scope: pointer lookup only. Legacy discovery stays read-only and separate. No write permission, legacy migration or synchronization is enabled.
