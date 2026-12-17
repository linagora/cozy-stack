## 2026-12-17, [Tech] CI runs the race tests of shared state under the race detector

- Decision: the Go tests workflow runs `go test -race` on the packages whose tests check state shared by every request, after the normal suite; `pkg/i18n` is the first. The rest of the suite stays without `-race`.
- Decided by: agent, on a review suggestion of Anton Shepilov on the fix of GHSA-rcv3-94jc-jqx7, to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: a test of a data race can pass without the detector, so the lock of the translations map could be removed with no test failing. The whole suite under `-race` would be much slower.
- Scope: `.github/workflows/go-tests.yml`. A package added to this step must run without CouchDB, Redis or OpenSearch, or with the services of the job.
