## 2026-12-30, [Tech] Publish only complete drive descriptions

- Decision: Apply the [membership bound](2026-12-21-bound-owned-drive-state-members.md) in the [drive description handler](2026-12-23-apply-the-drive-pointer-commands.md). Use the owner's `max_members_per_sharing` after filtering. If another entry would exceed the limit, dead-letter the request without publishing a state.
- Decided by: Codex, during the rework of [#5741](https://github.com/linagora/cozy-stack/pull/5741), 2026-12-30, to be confirmed by the maintainers.
- Why: Docs and Grist treat the v1 membership list as complete. Sending a partial list could remove access for members left out.
- Scope: This replaces the detached read in the earlier decision. The event format stays the same. Lowering the limit below an existing drive's membership stops its descriptions until the limit or membership changes.
