package rag

import (
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
)

// RootWorkspaceID is the openRAG workspace id of the root folder.
const RootWorkspaceID = rootWorkspaceID

// ReconcileWorkspacesForTest runs the workspace reconciliation against the
// assistants of the instance, with own the folder of the running reconcile
// job (only used when push is nil) and push the reconcile job hook.
func ReconcileWorkspacesForTest(inst *instance.Instance, own string, push func(dirID string) error) error {
	sc, err := loadScopes(inst, TestingLogger())
	if err != nil {
		return err
	}
	detach := func(file *vfs.FileDoc, workspaceID string) error {
		return detachFile(inst, file.DocID, workspaceID, TestingLogger())
	}
	return reconcileWorkspaces(inst, TestingLogger(), inst.RAGServer(), sc, own, push, detach)
}

// SetReconcilePushForTest replaces the reconcile job push; it returns a
// function restoring the real one (call it in t.Cleanup).
func SetReconcilePushForTest(fn func(inst *instance.Instance, dirID string) error) func() {
	old := pushReconcile
	pushReconcile = fn
	return func() { pushReconcile = old }
}

// IsRetryableForTest tells whether the error asks for another attempt (a
// transient failure), as opposed to one that is logged and skipped.
func IsRetryableForTest(err error) bool {
	return isRetryable(err)
}

// SetWakeUpMarginForTest replaces how long after its reset time a paused
// indexing wakes up; it returns a function restoring the real one.
func SetWakeUpMarginForTest(d time.Duration) func() {
	old := wakeUpMargin
	wakeUpMargin = d
	return func() { wakeUpMargin = old }
}

// SetChangesWindowForTest replaces the number of changes of the feed that a
// batch goes through at once; it returns a function restoring the real one.
func SetChangesWindowForTest(n int) func() {
	old := changesWindow
	changesWindow = n
	return func() { changesWindow = old }
}

// SetReconcileAdmissionEveryForTest replaces the number of files of a walk
// between two questions to the quota service; it returns a function restoring
// the real one.
func SetReconcileAdmissionEveryForTest(n int) func() {
	old := reconcileAdmissionEvery
	reconcileAdmissionEvery = n
	return func() { reconcileAdmissionEvery = old }
}

// SetUpdateConversationForTest replaces the write of the conversation that
// saves a message or an answer; it returns a function restoring the real one.
func SetUpdateConversationForTest(fn func(inst *instance.Instance, chat *ChatConversation) error) func() {
	old := updateConversation
	updateConversation = fn
	return func() { updateConversation = old }
}
