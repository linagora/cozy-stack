## 2026-12-21, [Architecture] Publish the Docs events on activity

- Decision: For the first rollout, the stack publishes the Drive events of Docs and Grist pointers like its other events: CloudEvents on the `activity` exchange, with their type as routing key (`rabbitmq.ActivityRequest` and `Publish`). There is no queue per organization. This replaces [Deliver authorized Drive events for Docs to one organization queue](2026-12-16-deliver-docs-events-to-one-organization.md).
- Decided by: Anton Shepilov, [comment on #5672](https://github.com/linagora/cozy-stack/pull/5672#issuecomment-7888595636)
- Why: all organizations are on the same RabbitMQ cluster, which we trust with every organization's data, and the Docs and Grist side services read these events from `activity` only.
- Scope: `pkg/rabbitmq`. Isolating the events per organization comes after the organization configuration (ADR 017), in #5716.
