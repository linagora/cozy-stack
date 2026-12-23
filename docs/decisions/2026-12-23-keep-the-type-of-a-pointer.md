## 2026-12-23, [Tech] Keep the type of a pointer

- Decision: The CouchDB indexer keeps the `mime` and `class` of a file that carries a `pointer` identity on every update: a rename, a `class` in a PATCH, a new content or a shared replica does not change them. The stack finds a pointer by its identity and its mime type, and the mime type is what opens it in its app.
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after the reviews of [#5747](https://github.com/linagora/cozy-stack/pull/5747); Crash-- (CTO) and Christophe Thiriot confirm or reject it.
- Why: `ModifyFileMetadata` takes the mime type from the extension when a PATCH carries `class` or changes the extension, and `.docs-note` has none: a pointer renamed in Drive lost its type, no longer opened in Docs, and the next `ensure` created a second one.
- Scope: `model/vfs` and `model/sharing`. A file that was given a content keeps its identity and its type.
