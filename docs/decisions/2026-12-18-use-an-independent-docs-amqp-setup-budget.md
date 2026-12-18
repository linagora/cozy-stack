## 2026-12-18, [Tech] Enforce a separate Docs AMQP setup budget

- Decision: A configured `connection_timeout` bounds one Docs setup attempt from TCP dial through opening the AMQP connection. Cancel a stalled attempt by closing its private socket, independently of any deadline set by the AMQP library. Stop this setup cancellation before handing over the connection, but keep the caller and overall transport deadline in force through publish and cleanup.
- Why: The AMQP client manages its own socket deadlines and they are not a reliable setup budget. A timed-out setup may retry while the overall deadline allows; a publish is still attempted at most once.
