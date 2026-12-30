package vfs

// TrashOrigin tells where a file or a directory was, by the ID of its parent,
// when the stack puts it in the trash: TrashedFromPersonal, or
// TrashedFromDrive followed by the IDs of the shared drives the instance owns
// that held it, separated by commas. The sharing package sets it, as the VFS
// cannot read the sharings. The trace is written by the stack only, and lets
// the pointers tell a file trashed from a drive from a personal one, whatever
// happens to the path after.
var TrashOrigin func(fs VFS, dirID string) string

const (
	TrashedFromPersonal = "personal"
	TrashedFromDrive    = "drive:"
)

func trashOrigin(fs VFS, dirID string) string {
	if TrashOrigin == nil {
		return ""
	}
	return TrashOrigin(fs, dirID)
}
