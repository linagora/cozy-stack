## 2026-12-23, [Architecture] Admit the whole first personal ensure batch before dispatch

- Decision: For the first personal root-document ensure, the Stack admits a batch only if every item fits the independently established target and the supported ensure form without explicit placement.
- Decided by: doubleface (project owner), via Pi leader on 2026-12-23.
- Why: Misrouting even the last command must not allow earlier items to write, and an unsupported operation must not look like a handled item.
- Scope: Detached command admission in `model/pointer`. Neither the decoded batch nor a grouping key establishes sender authority or binds the private folder. The Docs access recheck and the writer's checks still apply. This decision does not enable a consumer or set a broker settlement policy.
