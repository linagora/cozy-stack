## 2026-12-24, [Product] Tell the creation of every shared drive when the drive events are on

- Decision: A `pointers.drive_events` switch (off by default, independent of `pointers.member_events`) turns on, for every shared drive the instance owns, whether or not it holds a pointer: `com.twake.drive.sharing.drive.created.v1` on `activity` when the drive is saved, with the data of `com.twake.drive.sharing.drive.state.v1` (`sharing_id`, `instance`, `name`, `file_ids`, `members`, `at`). Docs receives these events when the switch is on.
- Decided by: Crash-- (CTO)
- Why: the Grist side service keeps one Grist workspace per shared drive, created with the drive and given its members, and places the pointer of a document made in Grist at the root of the drive. Today a drive publishes nothing until it holds a pointer, so the service cannot create the workspace before the first document.
- Limits: the events go to every reader of `activity`, with the name of every shared drive and the e-mails of its ready members. This is accepted: those readers are platform services behind the authentication of RabbitMQ, so there is no delivery to one sender only.
- Scope: `pkg/config` (the setting), `model/sharing` (the calls after the drive is saved) and `model/pointer` (the publication, through the `pointer-events` job).
