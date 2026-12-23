## 2026-12-23, [Product] The name of a personal pointer follows the app

- Decision: A personal pointer takes the title of its document in the app at each `ensure`. A rename made in the personal space of Drive lasts until the next `ensure` of that document.
- Decided by: agent, to be confirmed by Crash-- (CTO).
- Why: no event tells the side service of a rename in the personal space (only renames in shared drives are published), so Docs keeps its title and the pointer could not follow both.
- Scope: personal pointers in `model/pointer`. Publishing the personal renames, so that a rename in Drive renames the document, is a separate change.
