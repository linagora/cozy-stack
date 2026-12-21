## 2026-12-13, [Tech] The data API keeps the stored organization key of the bitwarden settings

- Decision: `PUT /data/io.cozy.settings/io.cozy.settings.bitwarden` writes the `encrypted_organization_key` already stored, whatever the client sends, and none when it creates the document; its response leaves the key out. The other fields stay writable. `POST /data/io.cozy.settings/` cannot choose this id, and `_bulk_docs` already refuses `io.cozy.settings`.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-13
- Why: the key is sealed with the vault key that every instance of the stack shares, and the stack opens any such box, so a client that can write `io.cozy.settings` could store the box of another instance and read its key from `GET /bitwarden/organizations/cozy`.
- Scope: `web/data` (`UpdateDoc`), and `model/move`, whose import skips a settings entry whose `_id` is not its name.
