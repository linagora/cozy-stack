## 2026-12-17, [Tech] A request reads the manifest of a webapp once

- Decision: `middlewares.GetWebapp` keeps the manifests read during a request in its echo context, keyed by instance and slug; the OAuth permissions of a linked app, the token exchange (CORS and client parameters), the session code grant and the JSON:API of an intent use it. `ParseJWT` empties it, so a websocket reads them again at each new token. `FillServices` uses the manifests it lists instead of reading each one again. Nothing is cached across requests.
- Decided by: agent ([#5582](https://github.com/linagora/cozy-stack/issues/5582)), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: an intent read the manifest of its client app 7 times over 3 requests; a cache across requests would have to follow installs, updates and uninstalls on every node, for permissions.
- Scope: `web/middlewares` (`GetWebapp`, `GetForOauth`), `web/auth` (token exchange, `isAppTokenExchangeToken`), `web/intents`, `model/intent` (`FillServices`), `model/app` (`ClientURLFor` replaces `ResolveClientURL`; `ExternalServiceURL` is removed).
