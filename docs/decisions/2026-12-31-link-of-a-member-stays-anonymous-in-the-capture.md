## 2026-12-31, [Product] The visitor of a link of a member stays anonymous in the capture

- Decision: a write made in a shared drive through a link of a member gives an event with an anonymous actor when the stack knows that the request came through a link. The member who made the link is not named.
- Decided by: Anton Shepilov, on [#5731](https://github.com/linagora/cozy-stack/pull/5731), after a [comment](https://github.com/linagora/cozy-stack/pull/5731#issuecomment-7989344978) by doubleface.
- Why: the member made the link, but did not act. The mails would name the wrong person, and the side service of Docs checks the permissions of the `author`.
- Scope: `web/middlewares/capture.go` and the consumers of `model/capture`, the pointer events included (`by: other`, with no `author`). Known limit: from another stack, the owner only sees the drive code of the member, so the event still names them ([The drive code of a member names that member in the capture](2026-12-17-drive-code-names-its-member-in-the-capture.md)).
