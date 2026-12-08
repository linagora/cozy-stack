package search

import (
	"context"
	"errors"
	"fmt"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/opensearch"
)

// ErrNotConfigured is returned when search is not configured on the stack.
var ErrNotConfigured = errors.New("search is not configured")

// Status is the indexing status of an instance.
type Status struct {
	Trigger bool `json:"trigger"`
	// LastSeq is the last change indexed, empty until the backfill has
	// indexed its first batch.
	LastSeq string `json:"last_seq"`
}

// Enable turns search on for an instance: it creates the indices if needed,
// the trigger that follows the changes, and pushes the first job (the
// backfill when the instance has never been indexed).
func Enable(ctx context.Context, inst *instance.Instance) error {
	client := config.GetConfig().Search
	if client == nil {
		return ErrNotConfigured
	}
	if err := EnsureIndices(ctx, client); err != nil {
		return err
	}
	if err := job.EnsureSearchTrigger(inst); err != nil {
		return err
	}
	return pushJob(inst)
}

// Reset drops the checkpoints of an instance, and pushes a job to index it
// again in place: the feeds read from their start also have the deleted files
// and sharings, so their documents are removed. The document of a file or drive
// that CouchDB has forgotten (no tombstone, as after a restored database) stays.
func Reset(ctx context.Context, inst *instance.Instance) error {
	client := config.GetConfig().Search
	if client == nil {
		return ErrNotConfigured
	}
	if err := EnsureIndices(ctx, client); err != nil {
		return err
	}
	if err := dropCheckpoints(inst); err != nil {
		return err
	}
	return pushJob(inst)
}

// RecreateIndices deletes the search indices and creates them again from the
// config, for example with other shards. They are empty after it: the
// instances must be reset.
func RecreateIndices(ctx context.Context) error {
	client := config.GetConfig().Search
	if client == nil {
		return ErrNotConfigured
	}
	// A cancel between the delete and the create would leave no index
	ctx = context.WithoutCancel(ctx)
	bodies := indexBodies(client)
	for _, name := range []string{FilesIndex, ScopesIndex} {
		if err := recreateIndex(ctx, client, name, bodies[name]); err != nil {
			return fmt.Errorf("recreate the %s index, run the rebuild again: %w", name, err)
		}
	}
	return nil
}

// recreateIndex deletes an index and creates it again. A bulk request in
// between makes OpenSearch create the index with its own settings: it is
// deleted again, a few times.
func recreateIndex(ctx context.Context, client *opensearch.Client, name string, body any) error {
	var err error
	for range 3 {
		if err = client.DeleteIndex(ctx, name); err != nil {
			return err
		}
		if err = client.CreateIndex(ctx, name, body); !alreadyExists(err) {
			return err
		}
	}
	return err
}

// dropCheckpoints drops the checkpoints of an instance under the index lock, so
// that a running job does not save its own after.
func dropCheckpoints(inst *instance.Instance) error {
	mu := config.Lock().LongOperation(inst, indexLockName)
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()
	if err := couchdb.DeleteCheckpoint(inst, consts.Files, checkpointDocID); err != nil {
		return err
	}
	// The scope docs are rebuilt from the sharings feed
	return couchdb.DeleteCheckpoint(inst, consts.Sharings, sharingsCheckpointDocID)
}

// GetStatus returns the indexing status of an instance.
func GetStatus(inst *instance.Instance) (*Status, error) {
	if config.GetConfig().Search == nil {
		return nil, ErrNotConfigured
	}
	cp, err := couchdb.LoadCheckpoint(inst, consts.Files, checkpointDocID)
	if err != nil {
		return nil, err
	}
	return &Status{Trigger: job.HasSearchTrigger(inst), LastSeq: cp.LastSeq}, nil
}
