## 2026-12-29, [Product] A ready entry without an instance makes no row of the members of a drive

- Decision: the table of the members told to the side services keeps only the ready entries with an instance, as the full list of the drive (`sharing.drive.state`) does. A ready entry without an instance, such as an e-mail delegated to an open sharing, makes no row, and the row of another entry of the same e-mail is read from the entries with an instance only. This completes the table of [Name a member of a drive by her instance, her e-mail as a fallback](2026-12-29-name-a-drive-member-by-her-instance.md), left as written.
- Decided by: agent (cozy-stack pointer session), to be confirmed by Crash-- (CTO), on the reading of the Grist session.
- Why: the member events and the full list of the drive describe the same table, so the side services read the same members from both.
- Limits:
  - Such an entry that gets its instance later, by the answer of her instance, is not told added, as it was ready already: the next full list of the drive gives her the documents.
  - A trace of a removal by e-mail alone written before this change is still sent, unless an entry with an instance has that e-mail.
- Scope: `model/sharing` (the table). The route that makes such an entry ready needs an open sharing. No current app creates an open drive, but the API allows it, and older open drives may exist.
