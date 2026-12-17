## 2026-12-17, [Product] No e-mail for a failed antivirus scan

- Decision: a scan that fails on clamd, Swift or the network is logged and retried; after the last attempt, the file keeps the `error` status without an e-mail. The antivirus e-mail is sent for `infected` and `skipped` files only.
- Decided by: Anton Shepilov, [issue #5681](https://github.com/linagora/cozy-stack/issues/5681), in an agent session on 2026-12-17.
- Why: `error` tells nothing about the file, and the e-mail showed the raw Go error to the user.
- Scope: `worker/antivirus`, with the retries of [#5685](https://github.com/linagora/cozy-stack/pull/5685). A file over clamd's `StreamMaxLength` also ends in `error`, so `StreamMaxLength` must be at least `max_file_size`.
