package vfs_test

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowsIgnoresNonWildcardPrefixDoctype(t *testing.T) {
	root := &vfs.DirDoc{DocID: consts.RootDirID, Fullpath: "/"}
	for _, typ := range []string{"io", "io.cozy"} {
		set := permission.Set{permission.Rule{Type: typ, Verbs: permission.ALL}}
		assert.Error(t, vfs.Allows(nil, set, permission.GET, root), typ)
	}
	for _, typ := range []string{consts.Files, consts.Files + ".*", "*"} {
		set := permission.Set{permission.Rule{Type: typ, Verbs: permission.ALL}}
		assert.NoError(t, vfs.Allows(nil, set, permission.GET, root), typ)
	}
}

func TestPermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	aferoFS := makeAferoFS(t)
	swiftFS := makeSwiftFS(t)

	var tests = []struct {
		name string
		fs   vfs.VFS
	}{
		{"afero", aferoFS},
		{"swift", swiftFS},
	}

	for _, tt := range tests {
		fs := tt.fs
		t.Run("Permissions", func(t *testing.T) {
			origtree := H{
				"root.txt": nil,
				"O/": H{
					"A/": H{
						"a1/": H{},
						"a2/": H{},
					},
					"B/": H{
						"b1.txt": nil,
						"c1.txt": nil,
					},
					"B2/": H{
						"b1.txt": nil,
						"c1.txt": nil,
					},
					"C/":    H{},
					"d.txt": nil,
				},
			}
			O := createTree(t, fs, origtree, consts.RootDirID)

			A, err := fs.DirByPath("/O/A")
			require.NoError(t, err)

			B, err := fs.DirByPath("/O/B")
			require.NoError(t, err)

			_, err = vfs.ModifyDirMetadata(fs, B, &vfs.DocPatch{
				Tags: &[]string{"testtagparent"},
			})
			assert.NoError(t, err)

			B2, err := fs.DirByPath("/O/B2")
			require.NoError(t, err)

			f, err := fs.FileByPath("/O/B/b1.txt")
			require.NoError(t, err)

			_, err = vfs.ModifyFileMetadata(fs, f, &vfs.DocPatch{
				Tags: &[]string{"testtag"},
			})
			assert.NoError(t, err)
			// reload
			f, err = fs.FileByPath("/O/B/b1.txt")
			require.NoError(t, err)

			// hack to have a Class attribute
			f.Class = "superfile"

			psetWholeType := permission.Set{
				permission.Rule{
					Type:  consts.Files,
					Verbs: permission.ALL,
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetWholeType, permission.GET, f))

			psetSelfID := permission.Set{
				permission.Rule{
					Type:   consts.Files,
					Verbs:  permission.ALL,
					Values: []string{f.ID()},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetSelfID, permission.GET, f))

			psetSelfAttributes := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "class",
					Values:   []string{"superfile"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetSelfAttributes, permission.GET, f))

			psetOnlyFiles := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "type",
					Values:   []string{"file"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetOnlyFiles, permission.GET, f))

			psetOnlyDirs := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "type",
					Values:   []string{"directory"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetOnlyDirs, permission.GET, B))

			psetMime := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "mime",
					Values:   []string{"text/plain"},
				},
			}
			f.Mime = "text/plain"
			assert.NoError(t, vfs.Allows(fs, psetMime, permission.GET, f))

			psetReferences := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "referenced_by",
					Values:   []string{"somealbumid"},
				},
			}
			f.ReferencedBy = []couchdb.DocReference{{Type: "io.cozy.albums", ID: "somealbumid"}}
			assert.NoError(t, vfs.Allows(fs, psetReferences, permission.GET, f))

			psetBadReferences := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "referenced_by",
					Values:   []string{"anotheralbumid"},
				},
			}
			assert.Error(t, vfs.Allows(fs, psetBadReferences, permission.GET, f))

			psetName := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "name",
					Values:   []string{"b1.txt"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetName, permission.GET, f))

			psetSelfTag := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "tags",
					Values:   []string{"testtag"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetSelfTag, permission.GET, f))

			psetParentID := permission.Set{
				permission.Rule{
					Type:   consts.Files,
					Verbs:  permission.ALL,
					Values: []string{O.ID()},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetParentID, permission.GET, f))

			psetSelfParentTag := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.ALL,
					Selector: "tags",
					Values:   []string{"testtagparent"},
				},
			}
			assert.NoError(t, vfs.Allows(fs, psetSelfParentTag, permission.GET, f))

			psetWrongType := permission.Set{
				permission.Rule{
					Type:   "io.cozy.not.files",
					Verbs:  permission.ALL,
					Values: []string{A.ID()},
				},
			}
			assert.Error(t, vfs.Allows(fs, psetWrongType, permission.GET, f))

			psetWrongVerb := permission.Set{
				permission.Rule{
					Type:   consts.Files,
					Verbs:  permission.Verbs(permission.POST),
					Values: []string{A.ID()},
				},
			}
			assert.Error(t, vfs.Allows(fs, psetWrongVerb, permission.GET, f))

			psetUncleID := permission.Set{
				permission.Rule{
					Type:   consts.Files,
					Verbs:  permission.ALL,
					Values: []string{B.ID()},
				},
			}
			assert.Error(t, vfs.Allows(fs, psetUncleID, permission.GET, B2))

			psetUnclePrefixID := permission.Set{
				permission.Rule{
					Type:   consts.Files,
					Verbs:  permission.ALL,
					Values: []string{A.ID()},
				},
			}
			assert.Error(t, vfs.Allows(fs, psetUnclePrefixID, permission.GET, f))

			// AllowsRule: rules by id checked against a referenced_by parent
			ref := couchdb.DocReference{Type: consts.Apps, ID: consts.Apps + "/mail"}
			for _, name := range []string{"/O/A", "/O/B"} {
				dir, err := fs.DirByPath(name)
				require.NoError(t, err)
				newdir := dir.Clone().(*vfs.DirDoc)
				newdir.ReferencedBy = []couchdb.DocReference{ref}
				require.NoError(t, fs.UpdateDirDoc(dir, newdir))
			}
			a1, err := fs.DirByPath("/O/A/a1")
			require.NoError(t, err)
			psetReferencedApp := permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.Verbs(permission.GET),
					Selector: "referenced_by",
					Values:   []string{ref.ID},
				},
			}
			byID := func(verbs permission.VerbSet, ids ...string) permission.Rule {
				return permission.Rule{Type: consts.Files, Verbs: verbs, Values: ids}
			}
			get := permission.Verbs(permission.GET)
			for _, verbs := range []permission.VerbSet{permission.ALL, nil, permission.Verbs()} {
				assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, byID(verbs, f.ID())), permission.ErrNotSubset)
				assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, byID(verbs, B2.ID())), permission.ErrNotSubset)
				assert.NoError(t, vfs.AllowsRule(fs, psetWholeType, byID(verbs, f.ID())))
			}
			assert.NoError(t, vfs.AllowsRule(fs, psetReferencedApp, byID(get, f.ID())))
			assert.NoError(t, vfs.AllowsRule(fs, psetReferencedApp, byID(get, a1.ID())))
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, byID(get, f.ID(), B2.ID())), permission.ErrNotSubset)
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, byID(get, "unknown-id")), permission.ErrNotSubset)
			// every rule is checked on each ancestor, not one rule per ancestor
			psetTwoSelectors := append(permission.Set{
				permission.Rule{
					Type:     consts.Files,
					Verbs:    permission.Verbs(permission.GET),
					Selector: "name",
					Values:   []string{"Home"},
				},
			}, psetReferencedApp...)
			assert.NoError(t, vfs.Allows(fs, psetTwoSelectors, permission.GET, f))
			root, err := fs.DirByID(consts.RootDirID)
			require.NoError(t, err)
			psetEmptyID := permission.Set{byID(get, "")}
			assert.Error(t, vfs.Allows(fs, psetEmptyID, permission.GET, root))
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetEmptyID, byID(get, consts.RootDirID)), permission.ErrNotSubset)
			psetEmptyID[0].Values = append(psetEmptyID[0].Values, f.ID())
			assert.NoError(t, vfs.Allows(fs, psetEmptyID, permission.GET, f))
			assert.NoError(t, vfs.AllowsRule(fs, psetEmptyID, byID(get, f.ID())))
			assert.Error(t, vfs.Allows(fs, psetEmptyID, permission.GET, root))
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetEmptyID, byID(get, consts.RootDirID)), permission.ErrNotSubset)

			assert.Error(t, vfs.Allows(fs, psetTwoSelectors, permission.GET, root))
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetTwoSelectors, byID(get, consts.RootDirID)), permission.ErrNotSubset)
			rootFile, err := fs.FileByPath("/root.txt")
			require.NoError(t, err)
			assert.Error(t, vfs.Allows(fs, psetTwoSelectors, permission.GET, rootFile))
			psetRoot := permission.Set{permission.Rule{
				Type: consts.Files, Verbs: get, Selector: "name", Values: []string{root.DocName},
			}}
			assert.NoError(t, vfs.Allows(fs, psetRoot, permission.GET, root))
			assert.NoError(t, vfs.Allows(fs, psetRoot, permission.GET, rootFile))
			assert.NoError(t, vfs.Allows(fs, psetRoot, permission.GET, f))
			assert.Error(t, vfs.Allows(fs, psetRoot, permission.POST, rootFile))
			assert.NoError(t, vfs.AllowsRule(fs, psetRoot, byID(get, consts.RootDirID)))
			assert.NoError(t, vfs.AllowsRule(fs, psetRoot, byID(get, rootFile.ID())))
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetRoot, byID(permission.Verbs(permission.POST), consts.RootDirID)), permission.ErrNotSubset)

			withSelector := byID(get, "testtag")
			withSelector.Selector = "tags"
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, withSelector), permission.ErrNotSubset)
			otherType := byID(get, f.ID())
			otherType.Type = "io.cozy.not.files"
			assert.ErrorIs(t, vfs.AllowsRule(fs, psetReferencedApp, otherType), permission.ErrNotSubset)
		})
	}
}
