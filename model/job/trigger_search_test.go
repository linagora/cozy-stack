package job_test

import (
	"testing"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureSearchTrigger(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	t.Setenv("COZY_SEARCH_OPENSEARCH_URL", "http://opensearch.example.net:9200") // not requested
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	require.NoError(t, job.EnsureSearchTrigger(inst))

	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var found []*job.TriggerInfos
	for _, trigger := range triggers {
		if infos := trigger.Infos(); infos.WorkerType == "search-index" {
			found = append(found, infos)
		}
	}
	require.Len(t, found, 1)
	assert.Equal(t, "@event", found[0].Type)
	assert.Equal(t, "io.cozy.files io.cozy.sharings", found[0].Arguments)
	assert.Equal(t, "5s", found[0].Debounce)
}
