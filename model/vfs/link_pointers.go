package vfs

import (
	"maps"

	"github.com/cozy/cozy-stack/model/permission"
)

// legacyExternalID is the key of the metadata where a pointer adopted from a
// legacy one keeps its external identity. A legacy pointer without the pointer
// field is unchanged.
const legacyExternalID = "externalId"

// HidesPointerIdentity tells if a request with this permission gets the
// pointers without their external identity: a public link, or the preview of
// a sharing. The pointer field stays, with its role, for the client to know
// the file is a pointer.
func HidesPointerIdentity(perm *permission.Permission) bool {
	return perm != nil && (perm.Type == permission.TypeShareByLink || perm.Type == permission.TypeSharePreview)
}

func withoutLegacyID[M ~map[string]interface{}](m M) M {
	if _, ok := m[legacyExternalID]; !ok {
		return m
	}
	m = maps.Clone(m)
	delete(m, legacyExternalID)
	return m
}

// WithoutPointerIdentity returns the file, or a copy of its pointer without
// the external identity, for a response.
func (f *FileDoc) WithoutPointerIdentity() *FileDoc {
	if f.Pointer == nil {
		return f
	}
	cloned := *f
	cloned.Pointer = &Pointer{Role: f.Pointer.Role}
	cloned.Metadata = withoutLegacyID(f.Metadata)
	return &cloned
}

// WithoutPointerIdentity returns a copy of a version of a pointer without the
// external identity of its metadata, for a response.
func (v *Version) WithoutPointerIdentity() *Version {
	cloned := *v
	cloned.Metadata = withoutLegacyID(v.Metadata)
	return &cloned
}
