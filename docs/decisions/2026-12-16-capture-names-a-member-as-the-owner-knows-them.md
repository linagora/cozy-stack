## 2026-12-16, [Product] The capture names a member as the owner knows them

- Decision: in the capture of the Drive activity, the name of a member is the one the owner of the sharing has for them, and the public name only when there is none.
- Decided by: JF-Cozy, in a conversation on 2026-12-16, on a [review comment](https://github.com/linagora/cozy-stack/pull/5653#discussion_r4947116786).
- Why: members choose their public name, so one could act under the name of somebody else.
- Scope: `web/middlewares/capture.go`, and the consumers of `model/capture`. The name shown in the trash does not change.
