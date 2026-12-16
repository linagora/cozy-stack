## 2026-12-16, [Tech] Adding members to a sharing applies them again after a conflict

- Decision: when the owner saves the members it adds and the sharing has changed meanwhile, the stack reloads it and adds the members again, up to 3 times, before it sends any invitation. A save that still fails is returned as an error; it was ignored before.
- Decided by: Anton Shepilov, on 2026-12-16.
- Why: an answer saved during the add, as auto-accept does about 100 ms after an invitation, made the stack drop the added member while it still answered 200 and sent the invitation. The answer of that member then got a 404. Applying the add again keeps the states that the invitations carry; the answers already retry their own save the same way.
- Scope: `model/sharing` (`AddGroupsAndContacts`, `AddMembers`), `POST /sharings/:id/recipients`, `POST /sharings/drives`.
