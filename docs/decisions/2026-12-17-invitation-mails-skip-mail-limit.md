## 2026-12-17, [Product] Every invitation of an add goes out, past the mail limit

- Decision: the invitation mails of a sharing skip the limit of 200 mails per hour of the instance, and an invitation that still cannot be sent fails the whole add with 400.
- Decided by: Anton Shepilov, in an agent session on 2026-12-17.
- Why: an owner adding a group of 256 members falls back to a mail for each shortcut that fails; past the limit, the add failed for a reason the owner cannot act on, while a member left out without an error would be worse.
- Scope: `model/sharing` (`Member.SendMail`, `SendInvitations`), `model/job` (`JobRequest.SkipRateLimit`), `POST /sharings/:id/recipients`, the `share-group` job.
