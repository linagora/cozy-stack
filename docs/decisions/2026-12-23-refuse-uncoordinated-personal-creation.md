## 2026-12-23, [Tech] Refuse personal creation without coordinated visibility

- Decision: Keep absence observable in the inventory, but fail the detached ensure selection explicitly on absence, including redelivery. Do not call the writer or acknowledge a successful mutation.
- Decided by: repository owner for the inactive #5660 integration.
- Why: The Afero lock starts after inventory and does not serialize share creation. An intervening writer can invalidate absence or change visibility without changing the folder revision. A second scan is not exclusion or proof of a previous write outcome.
- Scope: Personal ensure selection only. No queue registration, lock protocol, durable receipt, or changes to the sharing paths.
