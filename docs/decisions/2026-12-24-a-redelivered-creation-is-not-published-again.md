## 2026-12-24, [Tech] A redelivered creation is not published again

- Decision: A creation asked from Drive delivered again, which finds the pointer already there, writes nothing and publishes nothing. The proof is not kept on the file.
- Decided by: Crash-- (CTO), 2026-12-24, on the question Q3 of the step 5 note.
- Why: publishing it again would mean keeping the proof on the file, which the stack does not store ([Proof](../../model/pointer/command.go): "It is not stored").
- Scope: creation from Drive in `model/pointer`.
- Limit: the proof does stay in the message of the `pointer-events` job that publishes the event, in the `io.cozy.jobs` document of the instance, readable with a permission on that doctype. Keeping it out would mean publishing from the consumer and undoing the creation when the broker refuses, which this PR does not do.
