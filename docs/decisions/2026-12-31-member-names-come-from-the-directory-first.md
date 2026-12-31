## 2026-12-31, [Product] Member names come from the organization directory first

- Decision: with a centralized organization directory, a recipient names the members of a sharing from the directory first, then from its own contacts, as the recipient suggestions do. A personal contact no longer renames a colleague in the member list. A batch reads each email once from the directory.
- Decided by: Anton Shepilov, on 2026-12-31, after the 512-member load run of ADR 014.
- Why: the same names everywhere. Each recipient also looked up every member in its own contacts: in a batch of 512 members, these lookups took 76 s of 295 s. Now the batch asks the directory once, and a recipient looks up only the emails the directory lacks.
- Scope: `model/sharing` (`CreateRequest`, `UpdateRecipients`, `AcceptLocalMembers`), instances with `centralized_org_directory`. Without it, nothing changes.
