## 2026-12-30, [Tech] Look-alike keys of an app manifest are dropped when it is read

- Decision: when Stack reads an app or konnector document, it drops the top-level keys that only fold to a field name of the manifest (like `ſlug` for `slug`, or `Name` for `name`), rather than refusing such a package at install.
- Decided by: an agent session (Claude Code), 2026-12-30, for GHSA-93jv, to be confirmed by Anton Shepilov.
- Why: Go matches JSON keys to fields case-insensitively, so such a key could override the slug, state, version, source or permissions set by the installer. Dropping them on read also covers the documents already stored, with no migration: they are read without those keys and saved without them on their next update; a refusal at install would leave those documents as they are.
- Scope: `model/app` (`withoutFoldedKeys`, `WebappManifest.UnmarshalJSON`, `KonnManifest.UnmarshalJSON`). A manifest that writes a field in another case, like `Name`, loses that field.
