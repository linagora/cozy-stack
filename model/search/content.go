package search

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/abadojack/whatlanggo"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/note"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
)

const (
	// ContentWorkerType is the type of the jobs that index the text of the
	// files (ADR 015).
	ContentWorkerType = "search-index-content"
	// contentFlag is the feature flag that turns on the indexing of the text
	// of the files, for an instance or a context, and the search in the texts
	// for the caller.
	contentFlag = "search.content.enabled"
	// extractorVersion starts content_md5: raising it makes search.Reset
	// extract every file again.
	extractorVersion = "v1:"
	// langSample is the start of a text that the language detection reads.
	langSample = 16 << 10
	// previewAction is files.ActionPreview: the antivirus action that shows
	// the content of a file.
	previewAction = "preview"
)

// ContentMessage is the message of a search-index-content job.
type ContentMessage struct {
	IDs []string `json:"ids"`
}

// pushContentJob pushes a search-index-content job (a variable for the tests).
var pushContentJob = func(inst *instance.Instance, ids []string) error {
	msg, err := job.NewMessage(ContentMessage{IDs: ids})
	if err != nil {
		return err
	}
	_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: ContentWorkerType, Message: msg})
	return err
}

// pushStaleContentJob pushes a search-index-content job with the changed
// files whose indexed text is not the one of their current version. A file of
// a type with no text is left out, unless it still has the text of a previous
// version.
func pushStaleContentJob(ctx context.Context, client *opensearch.Client, inst *instance.Instance,
	av *config.AntivirusContextConfig, changes []couchdb.Change, parents map[string]*vfs.DirDoc) error {
	type candidate struct {
		id, key, md5 string
		hasText      bool
	}
	var candidates []candidate
	var keys []string
	for _, change := range changes {
		doc := change.Doc
		md5sum, _ := doc.M["md5sum"].(string)
		trashed, _ := doc.M["trashed"].(bool)
		if change.Deleted || doc.M["type"] != consts.FileType || md5sum == "" || trashed ||
			docSkipped(doc, parents) || !previewAllowed(av, changeAVStatus(doc)) {
			continue
		}
		mime, _ := doc.M["mime"].(string)
		key := Key(inst.Domain, change.DocID)
		candidates = append(candidates, candidate{change.DocID, key, extractorVersion + md5sum, hasText(mime)})
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil
	}
	indexed, err := loadContentVersions(ctx, client, keys)
	if err != nil {
		return err
	}
	var ids []string
	for _, c := range candidates {
		ic, ok := indexed[c.key]
		if !ok || ic.md5 == c.md5 || (ic.md5 == "" && !c.hasText) {
			continue
		}
		ids = append(ids, c.id)
	}
	if len(ids) == 0 {
		return nil
	}
	return pushContentJob(inst, ids)
}

// IndexContent writes the text of the files in the files index. For each file
// whose content_md5 is not the one of its current version, it extracts the
// text, detects its language, and updates its doc if the doc has not changed
// since it was read. Otherwise, the search-index job that changed it has
// pushed another job if the text is to update: so the jobs need no lock, and
// an old text is never written last. An error that a retry can fix is
// returned once the other files are done.
func IndexContent(ctx context.Context, inst *instance.Instance, ids []string, log logger.Logger) (err error) {
	client := config.GetConfig().Search
	if client == nil || len(ids) == 0 {
		return nil
	}
	// A source of the flags that cannot be read fails the job, which is
	// retried: its files would keep a stale text otherwise.
	if enabled, err := feature.EnabledStrict(inst, contentFlag); err != nil || !enabled {
		return err
	}
	next := 0 // The files from ids[next] are not done yet, nor those in failed
	var failed []string
	defer func() {
		// A job stopped with the stack is not run again, and it is the only
		// record that the texts of its files are stale.
		if !errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		left := append(failed, ids[next:]...)
		if perr := pushContentJob(inst, left); perr != nil {
			err = errors.Join(err, perr)
			return
		}
		log.Infof("stopped with the stack: %d file(s) pushed in a new job", len(left))
		err = job.ErrAbort
	}()

	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = Key(inst.Domain, id)
	}
	gone, err := destroyed(inst)
	if err != nil {
		return err
	}
	if gone {
		// A previous run of this job may have written them
		return clearContent(ctx, client, keys)
	}
	indexed, err := loadContentVersions(ctx, client, keys)
	if err != nil {
		return err
	}

	var written []string
	defer func() {
		if len(written) == 0 {
			return
		}
		// The purge of a destroyed instance skips the docs updated while it
		// runs (conflicts=proceed): the text of a deleted user must not stay.
		gone, gerr := destroyed(inst)
		if gerr == nil && gone {
			gerr = clearContent(context.WithoutCancel(ctx), client, written)
		}
		err = errors.Join(err, gerr)
	}()

	av := config.GetAntivirusConfig(inst.ContextName)
	var retry error
	for i, id := range ids {
		next = i
		if err := ctx.Err(); err != nil {
			return errors.Join(retry, err)
		}
		ic, ok := indexed[keys[i]]
		if !ok {
			continue // Not indexed yet: its search-index job pushes a job
		}
		file, err := inst.VFS().FileByID(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			retry, failed = err, append(failed, id)
			continue
		}
		md5 := extractorVersion + base64.StdEncoding.EncodeToString(file.MD5Sum)
		if ic.md5 == md5 || file.Trashed || len(file.MD5Sum) == 0 || !previewAllowed(av, fileAVStatus(file)) {
			continue
		}
		text, err := fileText(ctx, inst, file)
		if err != nil {
			log.Infof("the text of %s is not extracted: %s", id, err)
			retry, failed = err, append(failed, id)
			continue
		}
		// Before the write: one that OpenSearch applied with no answer is
		// cleared too
		written = append(written, keys[i])
		err = writeContent(ctx, client, keys[i], ic, contentDoc(text, md5))
		var osErr *opensearch.Error
		switch {
		case err == nil:
		case errors.As(err, &osErr) && osErr.DocID != "" &&
			(osErr.Status == http.StatusConflict || osErr.Status == http.StatusNotFound):
			// Changed or deleted since it was read
		case errors.As(err, &osErr) && osErr.DocID != "" && slices.Contains(refusedDocErrors, osErr.Type):
			log.Warnf("the text of %s is not indexed: %s", id, err)
		default:
			return errors.Join(retry, err)
		}
	}
	next = len(ids)
	return retry
}

// contentVersion is what the files index has of the text of a file.
type contentVersion struct {
	md5         string
	seqNo       int64
	primaryTerm int64
}

// loadContentVersions reads the content_md5 of the docs, without their text,
// with their versions, by key. A missing doc is not in the result.
func loadContentVersions(ctx context.Context, client *opensearch.Client, keys []string) (map[string]contentVersion, error) {
	var res struct {
		Docs []struct {
			ID          string `json:"_id"`
			Found       bool   `json:"found"`
			SeqNo       int64  `json:"_seq_no"`
			PrimaryTerm int64  `json:"_primary_term"`
			Source      struct {
				ContentMD5 string `json:"content_md5"`
			} `json:"_source"`
		} `json:"docs"`
	}
	if err := client.Mget(ctx, FilesIndex, keys, &res, "content_md5"); err != nil {
		return nil, err
	}
	indexed := make(map[string]contentVersion, len(res.Docs))
	for _, doc := range res.Docs {
		if doc.Found {
			indexed[doc.ID] = contentVersion{doc.Source.ContentMD5, doc.SeqNo, doc.PrimaryTerm}
		}
	}
	return indexed, nil
}

// writeContent updates the text of a doc, only if the doc is still at the
// version that was read: a 409 tells that it has changed.
func writeContent(ctx context.Context, client *opensearch.Client, key string, ic contentVersion, doc map[string]any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	_ = enc.Encode(map[string]any{"update": map[string]any{"_id": key, "if_seq_no": ic.seqNo, "if_primary_term": ic.primaryTerm}})
	_ = enc.Encode(map[string]any{"doc": doc})
	return client.Bulk(ctx, FilesIndex, buf.Bytes())
}

// clearContent removes the text of the docs, without creating the missing
// ones.
func clearContent(ctx context.Context, client *opensearch.Client, keys []string) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, key := range keys {
		_ = enc.Encode(map[string]any{"update": map[string]any{"_id": key, "retry_on_conflict": retryOnConflict}})
		_ = enc.Encode(map[string]any{"doc": contentDoc("", nil)})
	}
	err := client.Bulk(ctx, FilesIndex, buf.Bytes())
	var osErr *opensearch.Error
	if errors.As(err, &osErr) && osErr.Status == http.StatusNotFound {
		return nil // Already purged
	}
	return err
}

// contentDoc is the partial update of the text of a file: the text goes to the
// field of its language, and the fields of the other languages are cleared.
func contentDoc(text string, md5 any) map[string]any {
	fields := map[string]any{"und": nil}
	for _, l := range contentLangs {
		fields[l.code] = nil
	}
	var lang any
	if text != "" {
		code := detectLang(text)
		fields[code] = text
		lang = code
	}
	return map[string]any{"content": fields, "lang": lang, "content_md5": md5}
}

// detectLang returns the code of the language of a text among contentLangs,
// or und: another language, or a text too short to tell. A Cyrillic text is
// Russian unless another language is reliable: the languages close to Russian
// keep its confidence low, even on long texts.
func detectLang(text string) string {
	if len(text) > langSample {
		text = strings.ToValidUTF8(text[:langSample], "")
	}
	info := whatlanggo.Detect(text)
	if !info.IsReliable() {
		if info.Script == unicode.Cyrillic {
			return "ru"
		}
		return "und"
	}
	code := whatlanggo.LangToStringShort(info.Lang)
	for _, l := range contentLangs {
		if l.code == code {
			return code
		}
	}
	return "und"
}

// fileText returns the text of a file, from its metadata for a note.
func fileText(ctx context.Context, inst *instance.Instance, file *vfs.FileDoc) (string, error) {
	if file.Mime == consts.NoteMimeType {
		// A note with invalid metadata has no text: a retry would not give one
		text, _ := note.TextFromMetadata(file)
		return cleanText([]byte(text)), nil
	}
	if !hasText(file.Mime) || file.ByteSize > maxFileSize {
		return "", nil
	}
	f, err := inst.VFS().OpenFile(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return ExtractText(ctx, file.Mime, f, file.ByteSize)
}

// destroyed tells if the instance is being destroyed, or is gone (a variable
// for the tests).
var destroyed = func(inst *instance.Instance) (bool, error) {
	cur, err := instance.Get(inst.Domain)
	if errors.Is(err, instance.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return cur.Deleting || cur.ID() != inst.ID(), nil
}

// previewAllowed tells if the antivirus policy lets the content of a file be
// shown, as files.CheckAntivirusAction for a preview.
func previewAllowed(av *config.AntivirusContextConfig, status string) bool {
	if status == "" {
		status = vfs.AVStatusClean
	}
	return av.Allows(status, previewAction)
}

func changeAVStatus(doc couchdb.JSONDoc) string {
	scan, _ := doc.M["antivirus_scan"].(map[string]any)
	status, _ := scan["status"].(string)
	return status
}

func fileAVStatus(file *vfs.FileDoc) string {
	if file.AntivirusScan == nil {
		return ""
	}
	return file.AntivirusScan.Status
}
