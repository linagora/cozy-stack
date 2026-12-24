## 2026-12-24, [Product] A member creates in the shared drive of another instance

- Decision: A creation asked from a folder of a shared drive is in scope, also when the drive belongs to another instance than the person's. The command names the instance that owns the drive, the person as `member` (the host of her instance) and her instance as `fallback`. The pointer goes in the folder when she is a ready member who may write to the drive; otherwise it goes to the folder of the app on her instance.
- Decided by: Crash-- (CTO), 2026-12-24, on the question Q4 of the step 5 note.
- Why: Drive asks for a creation in a shared drive with the instance that owns it and the folder ([twake-drive#4759](https://github.com/linagora/twake-drive/pull/4759)), and the side service sends it with the member and the fallback.
- Scope: creation from Drive in `model/pointer`. A drive the instance does not own is not read: the owner applies the creation. The fallback instance must be on the same stack as the drive: otherwise a refused member goes to the dead letters, and the pointer comes with the next personal `sync` of her instance.
