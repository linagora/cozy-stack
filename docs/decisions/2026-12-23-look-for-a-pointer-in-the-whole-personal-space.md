## 2026-12-23, [Tech] Look for a personal pointer in the whole personal space

- Decision: Before creating a personal pointer, look for the server-owned identity of the document anywhere on the instance but in the shared drives it owns, under the `pointers` lock of the instance. A file in the trash is placed by the folder it comes from, a single-file drive root is in its drive, and a file in no known place (a missing folder, a folder of received sharings) counts as a personal pointer. Create only when nothing is found; an existing pointer is left as it is.
- Decided by: Christophe Thiriot, on Matrix (2026-12-23).
- Why: a person may move or trash the pointer; looking only in the app folder would create a second one.
- Scope: personal ensures in `model/pointer`. Bringing an existing pointer to the command (name, role, trash) comes with the update step.
