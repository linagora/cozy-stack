## 2026-12-17, [Product] The drive code of a member names that member in the capture

- Decision: a write made with the drive code of a member, from another stack or through a move on the same stack, gives an event that names that member. The name, the email and the domain of the actor all come from that member as the owner knows them, never from the request.
- Decided by: JF-Cozy, in a conversation on 2026-12-17, on a [review comment](https://github.com/linagora/cozy-stack/pull/5653#discussion_r4963383352).
- Why: a drive code belongs to one member, whose instance is one person, and it is the only identity the owner has for them.
- Scope: `web/middlewares/capture.go`, `web/sharings/move.go`, and the consumers of `model/capture`. The request attribution of #5682 keeps this case when the two are aligned.
