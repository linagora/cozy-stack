## 2026-12-23, [Tech] Page owned drive roots by sharing ID

- Decision: Enumerate the same active owned drives in ascending sharing ID order. Use the existing primary index and continue strictly after the last ID. Reject a null page rather than treating it as the end of the scan.
- Why: A Mango bookmark can skip a drive if the last sharing on the previous page is deleted. Missing a root can make a drive file look personal. The primary index avoids a new index but may examine non-matching sharings.
- Scope: `LoadOwnedDriveRoots` only. No change to the drive filter or ancestry rules. This is not a snapshot of drive placement.
