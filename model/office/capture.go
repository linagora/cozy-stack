package office

import (
	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
)

// RememberEditor keeps who opened an editing session with the right to write, as
// the callback of the document server names nobody. A token that stands for no
// person is not kept: the stack of a member uses one to open a document of a
// synchronized share, and it would name the owner of the instance.
func RememberEditor(inst *instance.Instance, origin *capture.Origin, key string) {
	if origin == nil || origin.Actor.Service {
		return
	}
	if err := GetStore().AddEditor(inst, key, *origin); err != nil {
		inst.Logger().WithNamespace("office").
			Warnf("Cannot remember the editor of the office session %s: %s", key, err)
	}
}

// captureSave gives one event per person who opened the editing session with the
// right to write, even if they typed nothing or have left since.
func captureSave(inst *instance.Instance, key string, file *vfs.FileDoc) {
	editors, err := GetStore().GetEditors(inst, key)
	if err != nil {
		inst.Logger().WithNamespace("office").
			Warnf("Cannot read the editors of the office session %s: %s", key, err)
		return
	}
	for _, origin := range editors {
		capture.Record(inst, capture.Event{
			Action: capture.Updated,
			Item:   capture.FileItem(file),
			Origin: origin,
		})
	}
}
