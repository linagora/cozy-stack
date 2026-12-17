package sharing

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/utils"
)

// SharingScope describes a single sharing scope that applies to a target file
// or folder. It is produced by matchScopes, for AccessResolver.scopesMatching
// and ResolveDocsForInstance, and merged by mergeScopes into an
// EffectiveAccess. Sharing is the backing sharing document and Member the
// matching member's entry inside it (the same object as Sharing.Members[i]):
// the pair is coherent by construction.
type SharingScope struct {
	Sharing    *Sharing
	Member     *Member
	RootID     string
	RootPath   string
	AccessMode string
}

// grantsWrite tells if the member can write through the scope. A one-way
// sharing (ReadOnlyRules) syncs no change back, so its recipients cannot write
// whatever their ReadOnly flag, but its owner keeps the write on the folder.
func (sc *SharingScope) grantsWrite() bool {
	if sc.Member.ReadOnly {
		return false
	}
	return sc.Member.Status == MemberStatusOwner || !sc.Sharing.ReadOnlyRules()
}

// EffectiveAccess is the merged result of all applicable additive sharing
// scopes for a target, from the perspective of the current instance. CanRead
// is true if the instance is a member of at least one applicable scope;
// CanWrite is true if at least one such scope grants write (highest right
// wins).
type EffectiveAccess struct {
	CanRead          bool
	CanWrite         bool
	SourceSharingIDs []string
}

// Can reports whether the effective access satisfies the given verb. GET
// requires CanRead; POST, PUT, PATCH and DELETE require CanWrite.
func (ea *EffectiveAccess) Can(verb permission.Verb) bool {
	if ea == nil {
		return false
	}
	switch verb {
	case permission.GET:
		return ea.CanRead
	case permission.POST, permission.PUT, permission.PATCH, permission.DELETE:
		return ea.CanWrite
	}
	return false
}

// AccessForDriveRecipient resolves a trusted recipient in this drive only.
// The caller must load the sharing on the owner and check the target's ancestry.
// More than one ready entry for the same instance is ambiguous.
func (s *Sharing) AccessForDriveRecipient(recipient *instance.Instance) (EffectiveAccess, error) {
	if recipient == nil || !s.Owner || !s.Active || !s.Drive || s.EffectiveAccessMode() != AccessModeAdditive {
		return EffectiveAccess{}, ErrInvalidSharing
	}
	var member *Member
	for i := range s.Members {
		m := &s.Members[i]
		if m.isReadyMemberOf(recipient) {
			if member != nil {
				return EffectiveAccess{}, ErrInvalidSharing
			}
			member = m
		}
	}
	if member == nil {
		return EffectiveAccess{}, nil
	}
	scope := SharingScope{Sharing: s, Member: member}
	return EffectiveAccess{CanRead: true, CanWrite: scope.grantsWrite(), SourceSharingIDs: []string{s.SID}}, nil
}

// AccessResolver computes the effective access for a target file or folder,
// covering the target itself (if shared) plus all shared ancestors on its
// path, filtered to scopes where the current instance is a member.
type AccessResolver struct {
	inst *instance.Instance
}

// NewAccessResolver builds an AccessResolver bound to an instance.
func NewAccessResolver(inst *instance.Instance) *AccessResolver {
	return &AccessResolver{inst: inst}
}

// Resolve returns the effective access for the given file or folder. The
// target's own share (if it is a shared file) and the shares of every
// ancestor directory are all considered. Scopes where the current instance
// is not a member are ignored. The highest permission wins: CanRead if at
// least one applicable scope, CanWrite if at least one non-read-only scope.
func (r *AccessResolver) Resolve(targetID string) (*EffectiveAccess, error) {
	return r.resolve(targetID, func(s *Sharing) *Member {
		return s.MemberFor(r.inst)
	})
}

// ResolveForMember returns the effective access for the given sharing member
// on the target file or folder. The member is matched across sharings by
// email or instance host (see Sharing.MemberMatching), which allows checking
// the access of a specific recipient on the owner's instance.
func (r *AccessResolver) ResolveForMember(targetID string, member *Member) (*EffectiveAccess, error) {
	return r.resolve(targetID, func(s *Sharing) *Member {
		return s.MemberMatching(member)
	})
}

// ResolveForRecipient returns the access the owner granted to the recipient's
// instance, including grants to its domain aliases in nested sharings.
func (r *AccessResolver) ResolveForRecipient(targetID string, recipient *instance.Instance) (*EffectiveAccess, error) {
	return r.resolve(targetID, func(s *Sharing) *Member {
		if !s.Owner {
			return nil
		}
		return s.readyMemberOf(recipient)
	})
}

// AccessTarget is a file or folder already loaded by the caller, for
// ResolveDocsForInstance. Exactly one of Dir and File must be non-nil.
type AccessTarget struct {
	Dir  *vfs.DirDoc
	File *vfs.FileDoc
}

// AccessResult is the effective access on one target of
// ResolveDocsForInstance, or the error that prevented resolving it.
type AccessResult struct {
	Access *EffectiveAccess
	Err    error
}

// ResolveDocsForInstance returns the effective access of another instance on
// several files and folders, with one result per target in the same order.
// The instance is the ready member of each sharing whose Cozy URL has one of
// its domains (see Sharing.readyMemberOf). The scopes are merged as by
// ResolveForMember, but in at most three requests whatever the number of
// targets: one for the parents of the files, one for the shared roots on all
// their paths and one for the sharings. An error specific to a target, like a
// missing parent, is put in its result; the returned error is for a failure
// of CouchDB.
func (r *AccessResolver) ResolveDocsForInstance(targets []AccessTarget, inst *instance.Instance) ([]AccessResult, error) {
	docs, err := r.scopesForDocs(targets, func(s *Sharing) *Member {
		return s.readyMemberOf(inst)
	})
	if err != nil {
		return nil, err
	}
	results := make([]AccessResult, len(docs))
	for i, doc := range docs {
		if doc.err != nil {
			results[i].Err = doc.err
			continue
		}
		results[i].Access = mergeScopes(doc.scopes)
	}
	return results, nil
}

// docScopes is what scopesForDocs resolves for one target: its full path and
// the scopes applying to it, or the error that prevented resolving it.
type docScopes struct {
	path   string
	scopes []SharingScope
	err    error
}

// scopesForDocs returns, for each target in the same order, the scopes where
// memberOf resolves a member. It is scopesMatching for several targets, in at
// most three requests whatever their number: one for the parents of the
// files, one for the shared roots on all their paths and one for the
// sharings. The returned error is for a failure of CouchDB.
func (r *AccessResolver) scopesForDocs(targets []AccessTarget, memberOf func(*Sharing) *Member) ([]docScopes, error) {
	docs := make([]docScopes, len(targets))
	fp, err := r.parentsPather(targets)
	if err != nil {
		return nil, err
	}

	ancestorPaths := make([][]string, len(targets))
	var allPaths []string
	seenPaths := make(map[string]struct{})
	for i, t := range targets {
		switch {
		case t.Dir != nil:
			docs[i].path = t.Dir.Fullpath
		case t.File != nil:
			docs[i].path, docs[i].err = t.File.Path(fp)
		default:
			docs[i].err = os.ErrNotExist
		}
		if docs[i].err != nil {
			continue
		}
		ancestorPaths[i] = r.ancestorPaths(docs[i].path, t.Dir != nil)
		for _, p := range ancestorPaths[i] {
			if _, ok := seenPaths[p]; !ok {
				seenPaths[p] = struct{}{}
				allPaths = append(allPaths, p)
			}
		}
	}

	roots, err := r.findSharedRoots(allPaths)
	if err != nil {
		return nil, err
	}

	rootsBySharing := make([]map[string]rootInfo, len(targets))
	seenSharings := make(map[string]struct{})
	var sharingIDs []string
	for i, t := range targets {
		if docs[i].err != nil {
			continue
		}
		rootsBySharing[i] = collectRoots(roots, ancestorPaths[i], t.File, docs[i].path)
		for id := range rootsBySharing[i] {
			if _, ok := seenSharings[id]; !ok {
				seenSharings[id] = struct{}{}
				sharingIDs = append(sharingIDs, id)
			}
		}
	}
	// Same order as for a single target, so that the scopes of each target are
	// listed as by scopesMatching.
	sort.Strings(sharingIDs)

	var sharings []*Sharing
	if len(sharingIDs) > 0 {
		sharings, err = r.loadSharings(sharingIDs)
		if err != nil {
			return nil, err
		}
	}

	for i := range targets {
		if docs[i].err != nil {
			continue
		}
		docs[i].scopes = matchScopes(sharings, rootsBySharing[i], memberOf)
	}
	return docs, nil
}

// parentsPather loads the parent directories of the target files in one
// request, and returns a pather that computes the paths of these files
// without any other request, including when a parent is missing.
func (r *AccessResolver) parentsPather(targets []AccessTarget) (vfs.FilePather, error) {
	var parentIDs []string
	seen := make(map[string]struct{})
	for _, t := range targets {
		if t.Dir != nil || t.File == nil {
			continue
		}
		id := t.File.DirID
		if id == consts.RootDirID || id == consts.TrashDirID {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			parentIDs = append(parentIDs, id)
		}
	}
	docs, err := vfs.DirOrFileDocsByIDs(r.inst, parentIDs)
	if err != nil {
		return nil, err
	}
	dirs := make(map[string]*vfs.DirDoc, len(parentIDs))
	for _, id := range parentIDs {
		var dir *vfs.DirDoc
		if doc, ok := docs[id]; ok {
			dir = doc.DirDoc
		}
		dirs[id] = dir
	}
	return vfs.NewFilePatherWithDirs(r.inst.VFS(), dirs), nil
}

// CrossesDriveBoundary reports whether moving a doc from one directory to
// another enters or leaves a drive, nested ones included, i.e. whether
// different drive sharings apply to the two directories. A drive rooted at
// the moved doc is under neither of them: it moves along with the doc.
func (r *AccessResolver) CrossesDriveBoundary(from, to *vfs.DirDoc) (bool, error) {
	fromIDs, err := r.driveSharingIDs(from)
	if err != nil {
		return false, err
	}
	toIDs, err := r.driveSharingIDs(to)
	if err != nil {
		return false, err
	}
	return !slices.Equal(fromIDs, toIDs), nil
}

// driveSharingIDs returns the sorted IDs of the drive sharings applying to the
// directory, i.e. rooted at it or at one of its ancestors. Only the drives the
// instance is a member of are kept.
func (r *AccessResolver) driveSharingIDs(dir *vfs.DirDoc) ([]string, error) {
	sharings, _, err := r.applicableSharingsForDoc(dir, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(sharings))
	for _, s := range sharings {
		if s.Drive && s.MemberFor(r.inst) != nil {
			ids = append(ids, s.SID)
		}
	}
	return ids, nil
}

func (r *AccessResolver) resolve(targetID string, memberOf func(*Sharing) *Member) (*EffectiveAccess, error) {
	scopes, err := r.scopesMatching(targetID, memberOf)
	if err != nil {
		return nil, err
	}
	return mergeScopes(scopes), nil
}

// mergeScopes aggregates the scopes applying to a target into its effective
// access.
func mergeScopes(scopes []SharingScope) *EffectiveAccess {
	ea := &EffectiveAccess{SourceSharingIDs: make([]string, 0, len(scopes))}
	for _, sc := range scopes {
		ea.SourceSharingIDs = append(ea.SourceSharingIDs, sc.Sharing.SID)
		ea.CanRead = true
		if sc.grantsWrite() {
			ea.CanWrite = true
		}
	}
	return ea
}

// rootInfo describes a shared root applying to a target: the directory (or
// file) that is the root of a sharing scope.
type rootInfo struct {
	RootID   string
	RootPath string
	RootName string
}

// scopesMatching loads the target, builds ancestor paths, finds shared roots
// on the path, adds the target's own file share if any, bulk-loads sharings,
// filters to active additive ones, and returns the scopes where memberOf
// resolves a member (nil member = scope does not apply).
func (r *AccessResolver) scopesMatching(targetID string, memberOf func(*Sharing) *Member) ([]SharingScope, error) {
	sharings, rootBySharing, err := r.applicableSharings(targetID)
	if err != nil {
		return nil, err
	}
	return matchScopes(sharings, rootBySharing, memberOf), nil
}

// matchScopes returns the scopes of the sharings that have a root in
// rootBySharing and where memberOf resolves a member.
func matchScopes(sharings []*Sharing, rootBySharing map[string]rootInfo, memberOf func(*Sharing) *Member) []SharingScope {
	scopes := make([]SharingScope, 0, len(sharings))
	for _, s := range sharings {
		info, ok := rootBySharing[s.SID]
		if !ok {
			continue
		}
		member := memberOf(s)
		if member == nil {
			continue
		}
		scopes = append(scopes, SharingScope{
			Sharing:    s,
			Member:     member,
			RootID:     info.RootID,
			RootPath:   info.RootPath,
			AccessMode: s.EffectiveAccessMode(),
		})
	}
	return scopes
}

// applicableSharings resolves the active additive sharings applying to the
// target: its own share (if it is a shared file) plus the shares of every
// ancestor directory, without any membership filtering. It also returns the
// root info of each sharing, keyed by sharing ID.
func (r *AccessResolver) applicableSharings(targetID string) ([]*Sharing, map[string]rootInfo, error) {
	dir, file, err := r.inst.VFS().DirOrFileByID(targetID)
	if err != nil {
		return nil, nil, err
	}
	if dir == nil && file == nil {
		return nil, nil, os.ErrNotExist
	}
	return r.applicableSharingsForDoc(dir, file)
}

// applicableSharingsForDoc is applicableSharings with the target doc already
// loaded by the caller (exactly one of dir/file must be non-nil).
func (r *AccessResolver) applicableSharingsForDoc(dir *vfs.DirDoc, file *vfs.FileDoc) ([]*Sharing, map[string]rootInfo, error) {
	fs := r.inst.VFS()

	var targetPath string
	var err error
	if dir != nil {
		targetPath = dir.Fullpath
	} else {
		targetPath, err = file.Path(fs)
		if err != nil {
			return nil, nil, err
		}
	}

	ancestorPaths := r.ancestorPaths(targetPath, dir != nil)
	roots, err := r.findSharedRoots(ancestorPaths)
	if err != nil {
		return nil, nil, err
	}
	rootBySharing := collectRoots(roots, ancestorPaths, file, targetPath)

	if len(rootBySharing) == 0 {
		return nil, nil, nil
	}

	sharingIDs := make([]string, 0, len(rootBySharing))
	for id := range rootBySharing {
		sharingIDs = append(sharingIDs, id)
	}
	// Stable order: the recipient list derived from these sharings must not
	// change between identical calls.
	sort.Strings(sharingIDs)

	sharings, err := r.loadSharings(sharingIDs)
	if err != nil {
		return nil, nil, err
	}
	return sharings, rootBySharing, nil
}

// sharedRootDoc is a document referenced by a sharing, found by
// findSharedRoots.
type sharedRootDoc struct {
	ID           string                 `json:"_id"`
	Type         string                 `json:"type"`
	Path         string                 `json:"path"`
	Name         string                 `json:"name"`
	ReferencedBy []couchdb.DocReference `json:"referenced_by"`
}

// findSharedRoots returns the directories at the given paths that are
// referenced by a sharing. It reads the referenced-by view, whose size grows
// with the number of shared documents, not of directories: a Mango $in on
// dir-by-path cannot use the index as a range and reads every directory.
func (r *AccessResolver) findSharedRoots(ancestorPaths []string) ([]sharedRootDoc, error) {
	if len(ancestorPaths) == 0 {
		return nil, nil
	}
	req := &couchdb.ViewRequest{
		StartKey:    []string{consts.Sharings},
		EndKey:      []string{consts.Sharings, couchdb.MaxString},
		IncludeDocs: true,
	}
	var res couchdb.ViewResponse
	if err := couchdb.ExecView(r.inst, couchdb.FilesReferencedByView, req, &res); err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(ancestorPaths))
	for _, p := range ancestorPaths {
		wanted[p] = struct{}{}
	}
	var roots []sharedRootDoc
	for _, row := range res.Rows {
		var doc sharedRootDoc
		if err := json.Unmarshal(row.Doc, &doc); err != nil {
			return nil, err
		}
		if _, ok := wanted[doc.Path]; !ok || doc.Type != consts.DirType {
			continue
		}
		// The view has one row per sharing for a root shared by several
		// sharings, all with the same doc: keep the first one only.
		delete(wanted, doc.Path)
		roots = append(roots, doc)
	}
	return roots, nil
}

// collectRoots returns the root info of each sharing applying to a target,
// keyed by sharing ID: the shared roots at its ancestor paths, then its own
// share if the target is a file. The roots at other paths are ignored, so the
// roots found for several targets at once can be given.
func collectRoots(roots []sharedRootDoc, ancestorPaths []string, file *vfs.FileDoc, targetPath string) map[string]rootInfo {
	// Collect (sharingID -> rootInfo) from ancestor dir roots.
	rootBySharing := make(map[string]rootInfo)
	for _, root := range roots {
		if !slices.Contains(ancestorPaths, root.Path) {
			continue
		}
		for _, ref := range root.ReferencedBy {
			if ref.Type == consts.Sharings {
				if _, ok := rootBySharing[ref.ID]; !ok {
					rootBySharing[ref.ID] = rootInfo{RootID: root.ID, RootPath: root.Path, RootName: root.Name}
				}
			}
		}
	}

	// XXX: findSharedRoots keeps only directories, so the file is not in roots; its
	// own scopes are added by hand so file shares stay additive at the target
	// level.
	if file != nil {
		for _, ref := range file.ReferencedBy {
			if ref.Type == consts.Sharings {
				if _, ok := rootBySharing[ref.ID]; !ok {
					rootBySharing[ref.ID] = rootInfo{RootID: file.DocID, RootPath: targetPath, RootName: file.DocName}
				}
			}
		}
	}
	return rootBySharing
}

// ancestorPaths returns the directory paths to query for shared roots. When
// the target is a directory, its own path is included (a dir can be a shared
// root). When the target is a file, only its parent directories are included.
func (r *AccessResolver) ancestorPaths(targetPath string, targetIsDir bool) []string {
	var paths []string
	current := path.Clean(targetPath)
	if !targetIsDir {
		current = path.Dir(current)
	}
	for {
		if current == "" || current == "." {
			break
		}
		paths = append(paths, current)
		if current == "/" {
			break
		}
		parent := path.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return paths
}

// loadSharings bulk-loads sharings by ID and keeps only the active additive
// ones. limited_access sharings are dropped in v1. Membership filtering is
// done by the callers (scopesMatching, ResolveDocsForInstance) so this helper
// stays reusable.
func (r *AccessResolver) loadSharings(ids []string) ([]*Sharing, error) {
	sharings, err := FindSharings(r.inst, ids)
	if err != nil {
		return nil, err
	}
	kept := make([]*Sharing, 0, len(sharings))
	for _, s := range sharings {
		if s == nil {
			continue
		}
		if !s.Active {
			continue
		}
		if s.EffectiveAccessMode() != AccessModeAdditive {
			continue
		}
		kept = append(kept, s)
	}
	return kept, nil
}

// NearestWritableSharing returns the sharing scope granting write access to
// the member that is nearest to the target: the shared root enclosing the
// target with the deepest path. Every applicable scope covers the target by
// construction, so the nearest one is the narrowest: a sharecode minted from
// it (see FileOpener.GetSharecode) lets the member act on the target without
// granting anything beyond their effective write scope. Returns nil when no
// applicable scope grants the member write.
//
// The email and the address of the members are not verified, so only the
// scopes at or below the root of the sharing withinID count, a scope above it
// would give more than this sharing. And only the entries with both the email
// and the address of member count, not one of them as for MemberMatching: the
// code minted from the scope is the credential of its entry.
func (r *AccessResolver) NearestWritableSharing(targetID string, member *Member, withinID string) (*SharingScope, error) {
	host := member.InstanceHost()
	scopes, err := r.scopesMatching(targetID, func(s *Sharing) *Member {
		for i := range s.Members {
			m := &s.Members[i]
			if m.Status == MemberStatusReady && m.Email == member.Email && m.InstanceHost() == host {
				return m
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The roots of the scopes all enclose the target: the longer path is the deeper one.
	minDepth := -1
	for i := range scopes {
		if scopes[i].Sharing.SID == withinID {
			minDepth = len(scopes[i].RootPath)
		}
	}
	if minDepth < 0 {
		return nil, nil
	}
	var nearest *SharingScope
	for i := range scopes {
		sc := &scopes[i]
		if !sc.grantsWrite() || len(sc.RootPath) < minDepth {
			continue
		}
		if nearest == nil || len(sc.RootPath) > len(nearest.RootPath) {
			nearest = sc
		}
	}
	return nearest, nil
}

// DriveForMember returns the scope of the drive to which an item belongs for
// a member, when an item can be in several drives. It must be called on the
// instance of the owner. Among the drives covering the target of which the
// member is a ready member, the ones where the member can write come first,
// then the outermost one, then the smallest sharing ID. It depends only on the
// position of the target, not on the route or the token of a request. Returns
// nil when no drive applies: a classic sharing does not count, and neither
// does the owner of a drive, who is not one of its ready members.
func (r *AccessResolver) DriveForMember(targetID string, member *Member) (*SharingScope, error) {
	scopes, err := r.scopesMatching(targetID, driveMemberMatching(member))
	if err != nil {
		return nil, err
	}
	return preferredDrive(scopes), nil
}

// DrivesForMember is DriveForMember for several files and folders already
// loaded by the caller: it returns the drive of each target in the same order,
// chosen by the same rule, or nil when no drive applies. The scope gives the
// ID of the drive (Sharing.SID), its root, from which PathFromRoot computes
// the path of the item, and the rights of the member (Member.ReadOnly). The
// sharings are shared between the scopes and must not be modified. At most
// three requests are made whatever the number of targets, as for
// ResolveDocsForInstance.
//
// Unlike DriveForMember, an item in the trash is in no drive, even a file that
// is the root of a drive, and a target that cannot be resolved (no doc, file
// with a missing parent) gets nil instead of an error. The returned error is
// for a failure of CouchDB.
func (r *AccessResolver) DrivesForMember(targets []AccessTarget, member *Member) ([]*SharingScope, error) {
	docs, err := r.scopesForDocs(targets, driveMemberMatching(member))
	if err != nil {
		return nil, err
	}
	drives := make([]*SharingScope, len(docs))
	for i, doc := range docs {
		if doc.err != nil || vfs.IsInTrash(doc.path) {
			continue
		}
		drives[i] = preferredDrive(doc.scopes)
	}
	return drives, nil
}

// driveMemberMatching resolves the member in the drives only, as by
// Sharing.MemberMatching: a classic sharing gives no scope.
func driveMemberMatching(member *Member) func(*Sharing) *Member {
	return func(s *Sharing) *Member {
		if !s.Drive {
			return nil
		}
		return s.MemberMatching(member)
	}
}

// preferredDrive returns the first of the drive scopes applying to a same
// target in the order of compareDriveScopes, or nil when there is none.
func preferredDrive(scopes []SharingScope) *SharingScope {
	if len(scopes) == 0 {
		return nil
	}
	drive := slices.MinFunc(scopes, compareDriveScopes)
	return &drive
}

// compareDriveScopes orders the scopes applying to a same target by preference
// for DriveForMember. They all cover the target, so their roots are on a single
// chain of ancestors: the shortest path is the outermost root.
func compareDriveScopes(a, b SharingScope) int {
	if a.Member.ReadOnly != b.Member.ReadOnly {
		if b.Member.ReadOnly {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(len(a.RootPath), len(b.RootPath)),
		cmp.Compare(a.Sharing.SID, b.Sharing.SID),
	)
}

// PathFromRoot returns the path of an item from the root of the scope, given
// its full path on the instance of the owner: dir.Fullpath or file.Path(fs).
// It starts with a slash and does not include the name of the root, so that
// nothing of the tree of the owner above the content of the scope is exposed:
// /a.txt for a file at the root and /sub/a.txt for a file in a subfolder. It is
// empty for the root itself, which is the only item of a file-root drive and has
// no path to display. Returns an error when the item is not under the root, e.g.
// when it has moved in the meantime.
func (sc *SharingScope) PathFromRoot(fullpath string) (string, error) {
	if fullpath == sc.RootPath {
		return "", nil
	}
	rel, ok := strings.CutPrefix(fullpath, utils.EnsureHasSuffix(sc.RootPath, "/"))
	if !ok {
		return "", errors.New("sharing: the path is not under the root of the scope")
	}
	return "/" + rel, nil
}

// NearestRestrictiveBoundary returns the closest limited_access boundary
// applying to the target. v1 has no limited_access mode, so it always
// returns nil.
//
// XXX: reserved for limited_access). v1 returns no boundary; upgrade path is
// to walk ancestors and stop at the first limited_access scope.
func (r *AccessResolver) NearestRestrictiveBoundary(targetID string) (*SharingScope, error) {
	return nil, nil
}

// ChildSharedRootsUnder returns shared roots nested under the given folder.
// v1 has no caller for it yet, so it returns nil.
//
// XXX: reserved for recursive move/copy/delete.
func (r *AccessResolver) ChildSharedRootsUnder(folderID string) ([]SharingScope, error) {
	return nil, nil
}
