// Package purge removes the search documents of an instance. It is apart from
// the search package so that the instance lifecycle can use it without an
// import cycle (search imports sharing, which imports the lifecycle).
package purge

import (
	"context"
	"errors"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

// Names of the search indices, before the configured prefix.
const (
	FilesIndex  = "files_v1"
	ScopesIndex = "share_scopes_v1"
)

// WorkerType is the type of the job that removes the search documents of a
// destroyed instance. It runs on the global prefixer, as the instance is gone.
const WorkerType = "search-purge"

// purgeRate is the number of documents per second deleted from an index by a
// purge: the indices are shared by all the instances.
const purgeRate = 1000

// ContentTimeout is the default timeout of a content job, which can write the
// text of a file after the first purge: the purge runs again lateMargin after
// it.
const ContentTimeout = time.Hour

const lateMargin = 10 * time.Minute

// lateDelay returns when the purge runs again: after the timeout of the
// content jobs, which the configuration can change.
func lateDelay() time.Duration {
	timeout := ContentTimeout
	for _, w := range config.GetConfig().Jobs.Workers {
		// search.ContentWorkerType, which imports this package
		if w.WorkerType == "search-index-content" && w.Timeout != nil {
			timeout = *w.Timeout
		}
	}
	return timeout + lateMargin
}

// Message is the message of a purge job.
type Message struct {
	Domain   string `json:"domain"`
	OwnerUID string `json:"owner_uid"`
}

// Schedule pushes a job that purges the search documents of a destroyed
// instance, retried on failure, and adds a trigger that runs it again after
// the content jobs. It does nothing when search is not configured.
func Schedule(domain, ownerUID string) error {
	if config.GetConfig().Search == nil {
		return nil
	}
	msg, err := job.NewMessage(Message{Domain: domain, OwnerUID: ownerUID})
	if err != nil {
		return err
	}
	if _, err := job.System().PushJob(prefixer.GlobalPrefixer, &job.JobRequest{WorkerType: WorkerType, Message: msg}); err != nil {
		return err
	}
	t, err := job.NewTrigger(prefixer.GlobalPrefixer, job.TriggerInfos{
		Type:       "@in",
		WorkerType: WorkerType,
		Arguments:  lateDelay().String(),
	}, msg)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

// CleanInstance starts deleting the documents of a destroyed instance from the
// search indices, in OpenSearch tasks that it does not wait for. The files are
// found by the id of the instance, so a new instance with the same domain
// keeps its own, and the files indexed before owner_uid by domain. The scope
// docs have only the domain: they are kept when another instance holds it. It
// does nothing when search is not configured.
func CleanInstance(ctx context.Context, domain, ownerUID string) error {
	client := config.GetConfig().Search
	if client == nil {
		return nil
	}
	if domain == "" || ownerUID == "" {
		return errors.New("purge: the domain and the owner uid are required")
	}
	byDomain := map[string]any{"term": map[string]any{"owner_instance_id": domain}}
	files := map[string]any{"bool": map[string]any{"should": []any{
		map[string]any{"term": map[string]any{"owner_uid": ownerUID}},
		map[string]any{"bool": map[string]any{
			"filter":   []any{byDomain},
			"must_not": []any{map[string]any{"exists": map[string]any{"field": "owner_uid"}}},
		}},
	}}}
	var errs []error
	if err := client.DeleteByQuery(ctx, FilesIndex, files, purgeRate); err != nil {
		errs = append(errs, err)
	}
	inst, err := instance.Get(domain)
	switch {
	case errors.Is(err, instance.ErrNotFound), err == nil && inst.ID() == ownerUID:
		// No scope doc is written once the databases are deleted: only the
		// owner's index job writes them
		if err := client.DeleteByQuery(ctx, ScopesIndex, byDomain, purgeRate); err != nil {
			errs = append(errs, err)
		}
	case err != nil:
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
