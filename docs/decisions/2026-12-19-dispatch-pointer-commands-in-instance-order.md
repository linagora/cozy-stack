## 2026-12-19, [Architecture] Dispatch pointer commands in instance order

- Decision: Dispatch commands serially within each resolved instance and work on at most the configured number of instances at once; a retryable item error is returned for the batch without skipping subsequent commands.
- Decided by: design from [#5464](https://github.com/linagora/cozy-stack/pull/5464) ([parallel batch commit](https://github.com/linagora/cozy-stack/commit/3357048ac)), retained by the project owner for the staged port (2026-12-19).
- Why: Item order can affect the final state on one instance, while an error on one item need not delay progress on the others.
- Scope: private dispatch in `model/pointer`; no consumer, writer, or automatic redelivery. The item applier decides which failures warrant redelivery.
