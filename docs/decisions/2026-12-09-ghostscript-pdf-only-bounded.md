## 2026-12-09, [Tech] Ghostscript only reads PDF files, for 30 seconds and 100 MB at most

- Decision: the extraction of a PDF page (`?Page=` on a download, the `pages` of an archive) refuses a file that does not start with `%PDF-`, stops Ghostscript after 30 seconds and refuses an output over 100 MB.
- Decided by: Anton Shepilov for the 30 seconds, in an agent session on 2026-12-09 (GHSA-85jq-4266-jrf8); the 100 MB and the strict header are the agent's, to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: Ghostscript also runs PostScript, where a program can loop or print forever, and the route is reachable from a public link; one such file kept a process busy for every instance of the stack.
- Scope: `pkg/pdf`, `GET /files/download/:id?Page=`, `GET /files/downloads/...?Page=`, the archives with `pages`, the `zip` worker; a PDF with bytes before its header is refused.
