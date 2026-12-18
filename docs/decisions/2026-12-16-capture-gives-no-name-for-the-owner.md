## 2026-12-16, [Architecture] The capture gives no name for the owner of the instance

- Decision: the event of a write that the owner of the instance makes tells that it is the owner, without their name. A consumer that needs the name reads it from the instance it is given.
- Decided by: JF-Cozy, on a [review comment](https://github.com/linagora/cozy-stack/pull/5653#discussion_r4946596662).
- Why: the name is a read of the settings in CouchDB for each write, and no planned consumer uses it. The name of a member comes from the sharing.
- Scope: `web/middlewares/capture.go`, and the consumers of `model/capture`.
