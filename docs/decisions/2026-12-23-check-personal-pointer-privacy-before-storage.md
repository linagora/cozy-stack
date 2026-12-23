## 2026-12-23, [Tech] Check personal pointer privacy before creating the physical file

- Decision: Under the Afero lock, check the folder, ancestors, shares, links and projected file visibility immediately before O_EXCL. Refuse non-private or uncertain results without creating anything. This replaces only the through-publication visibility requirement in [the reservation decision](2026-12-23-reserve-personal-pointer-creation.md).
- Decided by: repository owner, private coordination chat, 2026-12-23.
- Why: A later refusal could leave an unpublished object. A concurrent share or link on the folder or a parent after the last relevant read can expose the title under Drive permissions during physical creation, storage checks and the Files PUT. This grants no Docs content access and changes no Docs rights.
- Scope: Personal Afero creation only. Retain independent exclusion for integrity, including drive scope, ancestry, binding, storage and inventory through publication. No service reservation, activation, cleanup or retry change.
