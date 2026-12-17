## 2026-12-17, [Infra] Cap the antivirus scans with the worker concurrency

- Decision: the stacks that share a clamd run at most its `MaxThreads` scans all together: a few stacks run the `antivirus` worker, and the others set its `concurrency` to `0` and only push the scan jobs. There is no limit shared through Redis.
- Decided by: Anton Shepilov, [issue #5681](https://github.com/linagora/cozy-stack/issues/5681), in an agent session on 2026-12-17.
- Why: above `MaxThreads`, clamd queues the scans, stops reading every stream once its queue is full, and the scans time out. The jobs already wait in the shared Redis queue, so the config is enough.
- Scope: the deployment config (`jobs.workers.antivirus.concurrency`), `cozy.example.yaml`, `docs/workers.md`. A limit shared through Redis would only be needed if all the stacks must have the same config, for example with autoscaling.
