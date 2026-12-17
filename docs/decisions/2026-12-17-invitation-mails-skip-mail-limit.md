## 2026-12-17, [Product] Every invitation of an add goes out, past the mail limit

- Decision: the invitation mails of a sharing skip the limit of 200 mails per hour of the instance and count against their own limit of 1000 per hour; an invitation that still cannot be sent fails the whole add with 400.
- Decided by: Anton Shepilov, in an agent session on 2026-12-17.
- Why: an owner adding a group of 256 members falls back to a mail for each shortcut that fails; past the limit, the add failed for a reason the owner cannot act on, while a member left out without an error would be worse. The own limit keeps a ceiling on the mails that apps allowed to create sharings can send.
- Scope: every invitation mail (`Member.SendMail`): `SendInvitations`, `SendInvitationsToMembers`, the routes that add or re-invite members, open sharings, the `share-group` job; `model/job` (`JobRequest.SkipRateLimit`), `pkg/limits` (`SharingInviteType`).
