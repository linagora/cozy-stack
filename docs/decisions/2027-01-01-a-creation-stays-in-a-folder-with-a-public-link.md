## 2027-01-01, [Product] A creation from Drive stays in a personal folder with a public link

- Decision: A document created from Drive in a personal folder that a public link shows, or in a folder under it, gets its pointer in that folder. A folder that a sharing shares, or that a drive holds, keeps the rule of [A creation without folder goes to the app folder](2026-12-24-a-creation-without-folder-goes-to-the-app-folder.md): the pointer goes to the folder of the app. This replaces the public link in the last sentence of that decision.
- Decided by: Crash-- (CTO), 2027-01-01
- Why: a person creates the document where they are in Drive. A public link reads the pointer without its external identity, and Docs checks the access to the document at each open.
- Scope: the creation from Drive in `model/pointer`. The folder of the app is still never one with a public link.
