## 2026-12-25: the update check asks at the first start

**What changed**
- The daily request to the update receiver leaves for the first time when the API first starts, not 24 hours later
  (`internal/updatecheck`). A row of `v0.17.1` keeps its hour. The request, the receiver and the ways to turn it off are the same.
- The API sends the request while it holds the row of `updateCheck`, so the operator's switch, which writes that row, cannot
  cross a request of any replica. Its table is made beside the start of the API, not in it.
- The operator console informs after that request. Before it, the Compose script, the installer and the install guides do.

**Why**
- The project wants to know of an installation on its first day. An operator who wants no request sets it off before the first
  start ([docs/update-check.md](../../update-check.md#before-the-first-start)).

**Diagrams updated:** c1-context.md (Update receiver row).
