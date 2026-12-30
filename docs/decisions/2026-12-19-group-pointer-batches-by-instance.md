## 2026-12-19, [Architecture] Keep the order of pointer commands within an instance

- Decision: Group a pointer batch by resolved instance, including aliases, and keep the original item order within each group regardless of the resolution order.
- Decided by: design from [#5464](https://github.com/linagora/cozy-stack/pull/5464) ([parallel batch commit](https://github.com/linagora/cozy-stack/commit/3357048ac)), retained by the project owner for the staged port (2026-12-19, leader relay).
- Why: Commands for the same instance may affect the same destination even with different input hosts or document IDs.
- Scope: command grouping in `model/pointer` only. No queue registration, instance authorization, or command application.
