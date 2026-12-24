## 2026-12-24, [Tech] A pointer event is retried for a day

- Decision: When the `pointer-events` job still cannot publish after its last retry, for a reason that may pass (the broker away), it is pushed again by an `@in` trigger, with the same message and the same event ID: after 5 minutes, then twice longer each time up to an hour, for 24 hours from the first failure. Then the event is given up and logged as an error.
- Decided by: Crash-- (CTO), 2026-12-24, on the QA finding E3: no data may be lost.
- Why: the retries of the job sleep in the worker and end within five minutes; a trash done in Drive while the broker was away for longer was never told to Docs, and the nightly pass then put the pointer back. A trigger is stored in CouchDB and survives a restart of the stack, unlike a sleep in the worker.
- Scope: `model/pointer/events.go`. A later retry can reorder the events of a file, as the retries of the job already could; the side service compares the dates of the gestures.
