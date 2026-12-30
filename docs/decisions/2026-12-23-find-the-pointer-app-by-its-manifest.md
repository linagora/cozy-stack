## 2026-12-23, [Tech] Find the app of a pointer by its manifest

- Decision: The app of a new personal pointer is the one installed webapp whose manifest lists the mime type of the batch in its `pointers` field. The pointer goes to the `magic_folder` of that app. Neither the `app` nor the `folder` of the batch is read for the placement. No app or two apps declaring the type is a refusal.
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after the reviews of [#5747](https://github.com/linagora/cozy-stack/pull/5747); Crash-- (CTO) and Christophe Thiriot confirm or reject it.
- Why: the `app` of a batch names the side service (`docs-side-service`), not a webapp, and the Docs app is published as `docsng`. Docs and Grist then share the same code.
- Scope: personal pointer creation in `model/pointer`. An app without a valid `magic_folder` cannot receive pointers. `app.ListWebappsForIntents` also returns the `pointers` field, which extends [The intents list the apps with only the fields they read](2026-12-17-list-intent-apps-with-their-fields.md).
