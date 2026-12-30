## 2026-12-23, [Tech] Wait before a pointer batch goes back to the queue

- Decision: When a pointer batch fails for a reason that may pass, the consumer waits 1, 2, 4, 8 then 16 s, after the delivery count of the quorum queue, before sending it back. With a delivery limit of 5, an outage of about half a minute dead-letters it.
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after the reviews of [#5747](https://github.com/linagora/cozy-stack/pull/5747); Crash-- (CTO) and Christophe Thiriot confirm or reject it.
- Why: the queue runner sends a failed message back at once, so a CouchDB conflict or an app being updated used up the five deliveries in milliseconds.
- Scope: `stack.drive.pointers`. The queue has one active consumer: while it waits, the commands of every instance wait. A dead letter holds the titles of the documents.
