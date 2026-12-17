## 2026-12-17, [Tech] Bind personal pointer folders by ID

- Decision: For new personal Docs pointers without an explicit destination, use the ready docs app's `magic_folder` manifest name, optionally translated by `locales[locale].magic_folder`. Create a fresh root directory with a numeric suffix on collision. Keep its ID in a Stack-only per-instance binding, not in public file references. Never rename it on locale changes.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: A name or an app reference can designate a folder that already belongs to a shared drive. A previously private folder can also be shared later.
- Scope: #5659, candidate only. Check the entire ancestry each time. Follow private moves and renames. Replace the binding on confirmed sharing, leaving the old folder intact. Refuse unreadable ancestry or an exposed root. An interrupted creation may leave an empty folder; do not adopt it. No command handler or pointer writes. Before activation, guard the actual write against concurrent sharing and moves, and deploy binding protection on all nodes.
