## 2026-12-18, [Tech] Preserve a known AMQP return at cancellation

- Decision: If publication is canceled after an unroutable message return has been received or buffered by the observer, report that return instead of the cancellation. Otherwise do not wait for a future broker result beyond the caller's deadline.
- Why: A return establishes that there was no matching route; cancellation alone leaves delivery unknown. Neither outcome causes the Docs publisher to retry a send.
