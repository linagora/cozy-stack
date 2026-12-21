## 2026-12-21, [Tech] Bind one personal pointer folder per app

- Decision: A new personal pointer without an explicit destination goes to the folder of its own webapp: the `magic_folder` of that ready app's manifest, bound under the app's slug. Docs keeps its `docs` binding, and Grist gets its own folder.
- Decided by: Anton Shepilov, [review comment](https://github.com/linagora/cozy-stack/pull/5704#issuecomment-7898532129)
- Why: the Grist side service sends the same pointer commands as the Docs one, so the stack serves both with the same code.
- Scope: the folder binding of `model/pointer`. Replaces the "docs app" part of [Bind personal pointer folders by ID](2026-12-17-bind-personal-pointer-folders.md), the rest of it stands. How a batch names its webapp is left to the writer.
