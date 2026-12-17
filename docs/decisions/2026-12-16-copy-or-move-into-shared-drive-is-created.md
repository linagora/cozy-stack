## 2026-12-16, [Product] A copy or a move into a shared drive counts as created

- Decision: in the capture of the Drive activity, a copy or a move into a shared drive is `created`, like an upload: for each folder and file it creates there, or once for the file or folder moved between two drives of the same instance, where nothing is created.
- Decided by: JF-Cozy, in a conversation on 2026-12-16, applied in [#5653](https://github.com/linagora/cozy-stack/pull/5653).
- Why: between two servers, the stack of the owner only receives uploads and folder creations. The same gesture says the same thing when both instances are on one stack, or when both drives are on one instance.
- Scope: `model/capture`, `web/sharings/move.go`, and the consumers of the capture. ADR 019 proposed a single `moved` event instead.
