## 2026-12-21, [Architecture] Bound the internal owned-drive membership list

- Decision: Limit the internal owner-drive snapshot to the supplied member bound and mark it as truncated only when another eligible member remains.
- Decided by: doubleface (project owner), via Pi leader on 2026-12-21.
- Why: A partial membership list must not be mistaken for a complete one.
- Scope: Detached Stack read in `model/pointer`. No wire field, deployed limit, age policy, or new grant. The caller must independently authorize the exact owner and sharing before reading.
