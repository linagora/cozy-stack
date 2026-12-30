## 2026-12-30, [Tech] A linked-app token mints a session code only for a client bound to an OIDC session

- Decision: a linked-app token mints a session code (`POST /auth/session_code`, `POST /intents?force_session_id=true`) only when its OAuth client has an OIDC session id. Only an IdP login sets it (the token exchange, or `POST /oidc/access_token`). A client from `POST /auth/register` never has one: `Create` clears it and `Update` keeps the stored value.
- Decided by: an agent session (Claude Code), 2026-12-30, for GHSA-vm5q, to be confirmed by Anton Shepilov.
- Why: the OIDC session id and not a new flag: every client of an app exchange already has one, as the exchange requires a `sid` since it exists, so existing exchanged clients keep working without redoing the exchange. A new flag would be missing on them until their next exchange.
- Scope: `web/auth` (`isAppTokenExchangeToken`).
