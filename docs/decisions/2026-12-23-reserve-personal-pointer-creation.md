## 2026-12-23, [Tech] Require a separate reservation for personal pointer creation

- Decision: Serialize participating commands on the instance's `pointers` lock but keep service creation closed until separate, effective exclusion protects the inventory and the projected file's privacy through the first Files write.
- Decided by: repository owner, private coordination chat, 2026-12-23.
- Why: Neither the command lock nor the VFS lock excludes a concurrent share or permission change, and a selector may cover the new file without matching its parent.
- Scope: Personal Docs ensure on Afero. Exclusive command ingress is not storage or visibility coordination. An isolated fixture can demonstrate creation, not authorize activation.
