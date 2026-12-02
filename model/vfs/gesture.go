package vfs

// Who makes a write, as the request tells it. A write that names nobody (a
// replication, a worker, an import) is nobody's.
const (
	// ByOwner is the owner of the instance, by one of their apps or clients.
	ByOwner = "owner"
	// ByMember is a member of a shared drive, named by the Author.
	ByMember = "member"
	// ByLink is whoever holds a link.
	ByLink = "link"
	// ByOther is anything else that has a token: a konnector, for example.
	ByOther = "other"
)

// Gesture tells who makes a write. It is carried in memory, from the request
// to FileChanged and DirChanged, and never stored.
type Gesture struct {
	By     string
	Author *Author
}

// MarkGesture records who makes the write of this file.
func (f *FileDoc) MarkGesture(g Gesture) { f.gesture = g }

// Gesture returns who makes the write of this file.
func (f *FileDoc) Gesture() Gesture { return f.gesture }

// Author returns the member who makes the write of this file, if marked.
func (f *FileDoc) Author() *Author { return f.gesture.Author }

// MarkGesture records who makes the write of this folder: it is also who
// makes the one of the files below that go with it.
func (d *DirDoc) MarkGesture(g Gesture) { d.gesture = g }

// Gesture returns who makes the write of this folder.
func (d *DirDoc) Gesture() Gesture { return d.gesture }

// MarkCreationProof records the proof of the command that creates this file,
// told by the event of that creation only.
func (f *FileDoc) MarkCreationProof(proof string) { f.creationProof = proof }

// CreationProof returns the proof of the command that creates this file.
func (f *FileDoc) CreationProof() string { return f.creationProof }
