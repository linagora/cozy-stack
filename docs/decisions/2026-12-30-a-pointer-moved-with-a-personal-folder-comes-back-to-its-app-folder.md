## 2026-12-30, [Product] A pointer moved with a personal folder comes back to the folder of its app

- Decision: when a person moves a folder of her personal space into a drive of another instance of the stack, and the app refuses the move of a pointer under it, the pointer comes back to the folder of its app in her personal space (the one the `ensure` of a new document uses), since the move destroys the folders it left. The move route keeps, before each pointer leaves, that it left the personal space, under the folder its event names (`from.dir_id`); the move back of the side service (an `ensure` with that `dirId`, without `fileId` or `proof`) then writes the pointer in the folder of its app, with the checks of a pointer moved alone: within a day, once, for a command read after the move, and nothing when the personal space already holds a live pointer of the document. This replaces, for the personal space, the limit "a folder that was in no drive" of [A pointer moved with its folder comes back at the root of the drive](2026-12-29-a-pointer-moved-with-its-folder-comes-back-at-the-root-of-the-drive.md).
- Decided by: Crash-- (CTO), 2026-12-30.
- Why: refused, the pointer stays in the drive the person moved it to, and her personal space loses its document. Only she reads the folder of the app, as she read the folder the pointer left.
- Limits:
  - The documents of one folder come back side by side in the folder of the app, without their folders; two of the same name, or one named as a file already there, get a free name.
  - When the folder of the app was moved into a drive, or a file holds its name, a new folder is made, as for a new document. When none can be made, the move back is refused and the pointer stays where it arrived.
  - Within one instance, a pointer moved with its folder keeps that folder, and the side service leaves it there.
- Scope: `web/sharings` (the move of a folder between two instances) and `model/pointer` (the record and the move back).
