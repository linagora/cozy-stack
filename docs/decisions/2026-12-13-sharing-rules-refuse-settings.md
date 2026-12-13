## 2026-12-13, [Tech] Sharing rules refuse the settings

- Decision: `ValidateRules` refuses a rule on `io.cozy.settings`. A sharing created before with such a rule keeps it, with no migration, but the replication no longer writes the settings it receives, and `cozy-stack check sharings` reports it as `invalid_rules`.
- Decided by: Anton Shepilov, in a session with an agent (Claude Code), 2026-12-13
- Why: a peer writes what it sends into the doctypes of the rules, here the instance settings or an organization key sealed by another instance.
- Scope: `model/sharing` (`ValidateRules`: creation, sharing requests, track triggers, `check sharings`; `ApplyBulkDocs`).
