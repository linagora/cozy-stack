## 2026-12-16, [Product] A sharing notification mail only counts the lines it leaves out

- Decision: beyond its maximum of lines, a mail shows the number of the others, with no CSV file and no "see more" button. The counters of a digest include them.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16, after a [review comment](https://github.com/linagora/cozy-stack/pull/5652#discussion_r4948389282) of Anton Shepilov.
- Why: the lines are already grouped per person and action. A "see more" button needs a screen in Drive and a route to read the journal, and a CSV file has to share its format with the per-link report.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), points 5 and 8, the instant mail and the digests.
