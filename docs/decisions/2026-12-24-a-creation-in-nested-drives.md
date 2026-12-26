## 2026-12-24, [Product] A creation in nested drives names the closest drive

- Decision: When the folder of a creation asked from Drive is in two nested shared drives, the pointer and its event belong to the drive whose root is the closest to the folder (the lowest in the tree), among the drives the member may write to.
- Decided by: Crash-- (CTO), 2026-12-24, on R5 of Christophe Thiriot's second review of [#5752](https://github.com/linagora/cozy-stack/pull/5752).
- Why: Drive sends the same owner instance and folder from either view; the closest drive is the one the folder is directly in.
- Scope: creation from Drive in `model/pointer`.
