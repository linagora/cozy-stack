package vfs

import (
	"maps"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/realtime"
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

// HideJSONPointerIdentity removes the external identity of the pointer from
// the JSON of a file, and keeps the pointer field with its role.
func HideJSONPointerIdentity(m map[string]interface{}) {
	pointer, ok := m["pointer"].(map[string]interface{})
	if !ok {
		return
	}
	hidden := map[string]interface{}{}
	if role, ok := pointer["role"]; ok {
		hidden["role"] = role
	}
	m["pointer"] = hidden
	if metadata, ok := m["metadata"].(map[string]interface{}); ok {
		m["metadata"] = withoutLegacyID(metadata)
	}
}

// HideEventPointerIdentity copies a file event without the external identity
// of its pointer.
func HideEventPointerIdentity(doc realtime.Doc) realtime.Doc {
	switch d := doc.(type) {
	case *FileDoc:
		return d.WithoutPointerIdentity()
	case *realtime.JSONDoc:
		m := maps.Clone(d.M)
		HideJSONPointerIdentity(m)
		return &realtime.JSONDoc{Type: d.Type, M: m}
	case *couchdb.JSONDoc:
		m := maps.Clone(d.M)
		HideJSONPointerIdentity(m)
		return &couchdb.JSONDoc{Type: d.Type, M: m}
	}
	return doc
}
