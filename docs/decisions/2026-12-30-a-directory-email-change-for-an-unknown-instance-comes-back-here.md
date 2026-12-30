## 2026-12-30, [Tech] A directory email change for an unknown instance comes back to this stack

- Decision: a `b2b.member.updated` whose instance is not on this stack goes back to the queue and comes back to this same stack, as the queue, as the stack declares it (`declare: true`), has a single active consumer. With the delivery limit of 5 of `cozy.example.yaml`, it waits 1, 2, 4, 8, 16 then 16 s over its six tries, 47 s in all, then goes to the dead letter queue.
- Decided by: agent (cozy-stack pointer session), to be confirmed by Crash-- (CTO), on the change of [#5775](https://github.com/linagora/cozy-stack/pull/5775), after the review of Christophe Thiriot on [#5777](https://github.com/linagora/cozy-stack/pull/5777).
- Why: the limit written with the change gave "about fifteen seconds" and read as if another stack could take the message. The back off waits 16 s at most per try, and no other stack reads the queue while this one is active.
- Limits: two stacks sharing a broker would each need their own queue. A queue the deployment declares itself may have no single active consumer.
- Scope: documentation only. Replaces the limit on an instance on another stack in [The directory changes the email of a member](2026-12-30-the-directory-changes-the-email-of-a-member.md), the rest of it stands.
