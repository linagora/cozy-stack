## 2026-12-24, [Product] A creation whose folder is gone goes to the folder of the app

- Decision: When the folder of a creation asked from Drive (`dirId`) is gone, in the trash or in no known place, and the command gives no `fallback`, the pointer goes to the `magic_folder` of the app on the instance. With a `fallback`, it goes to the `magic_folder` of the app on the fallback instance. With a `member` and no `fallback`, the item is refused: the folder of the app of the owner is not hers. A personal folder shared by a sharing or a link counts as gone, as for any personal pointer.
- Decided by: Crash-- (CTO), 2026-12-24, on the question Q2 of the step 5 note.
- Why: the person created a document and must find it somewhere in Drive.
- Scope: creation from Drive in `model/pointer`.
