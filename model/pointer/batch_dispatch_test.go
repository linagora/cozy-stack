package pointer

import (
	"errors"
	"maps"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
)

func TestDispatchBatchOrdersInstanceAliasesAndLimitsWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const alice, alias, bob, charlie = "alice.example", "alias.example", "bob.example", "charlie.example"
		// synctest's clock starts on 2000-01-01.
		b, err := ParseBatch([]byte(`{
			"app": "fixture", "mime": "application/vnd.twake.docs", "folder": "Docs",
			"items": [
				{"instance":"alice.example","op":"ensure","externalId":"doc","name":"Draft","asOf":"1999-12-31T23:59:58Z"},
				{"instance":"bob.example","op":"ensure","externalId":"doc","name":"Bob's draft","asOf":"1999-12-31T23:59:58Z"},
				{"instance":"alias.example","op":"remove","externalId":"doc","asOf":"1999-12-31T23:59:59Z"},
				{"instance":"charlie.example","op":"ensure","externalId":"doc","name":"Charlie's draft","asOf":"1999-12-31T23:59:58Z"}
			]
		}`))
		require.NoError(t, err)
		domainOf := func(host string) string {
			if host == alias {
				return alice
			}
			return host
		}

		releaseAlice := make(chan struct{})
		releaseBob := make(chan struct{})
		state := map[string]string{}
		var mu sync.Mutex
		done := make(chan error, 1)
		go func() {
			done <- dispatchBatch(b, domainOf, 2, func(batch *Batch, it *BatchItem) error {
				if err := it.check(batch); err != nil {
					return err
				}
				domain := domainOf(it.Instance)
				mu.Lock()
				if it.Op == OpEnsure {
					state[domain] = it.Name
				} else {
					delete(state, domain)
				}
				mu.Unlock()

				switch it.Instance {
				case alice:
					<-releaseAlice
				case bob:
					<-releaseBob
				}
				return nil
			})
		}()

		synctest.Wait()
		whileBothBusy := maps.Clone(state)
		close(releaseBob)
		synctest.Wait()
		whileAliceBusy := maps.Clone(state)
		close(releaseAlice)

		require.NoError(t, <-done)
		require.Equal(t, map[string]string{alice: "Draft", bob: "Bob's draft"}, whileBothBusy)
		require.Equal(t, map[string]string{
			alice: "Draft", bob: "Bob's draft", charlie: "Charlie's draft",
		}, whileAliceBusy)
		require.Equal(t, map[string]string{bob: "Bob's draft", charlie: "Charlie's draft"}, state)
	})
}

func TestDispatchBatchLetsOtherCommandsProgressAfterFailure(t *testing.T) {
	const alice, bob = "alice.example", "bob.example"
	unavailable := errors.New("instance temporarily unavailable")
	for _, tc := range []struct {
		name      string
		fail      func() error
		wantState map[string]string
	}{
		{
			name:      "retryable error",
			fail:      func() error { return unavailable },
			wantState: map[string]string{alice: "Next draft", bob: "Bob's draft"},
		},
		{
			name:      "panic stops just its group",
			fail:      func() error { panic("application panic") },
			wantState: map[string]string{bob: "Bob's draft"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &Batch{Items: []BatchItem{
				{Instance: alice, Name: "Failed draft"},
				{Instance: bob, Name: "Bob's draft"},
				{Instance: alice, Name: "Next draft"},
			}}
			state := map[string]string{}
			err := dispatchBatch(b, func(host string) string { return host }, 0, func(_ *Batch, it *BatchItem) error {
				if it.Name == "Failed draft" {
					return tc.fail()
				}
				state[it.Instance] = it.Name
				return nil
			})

			if tc.name == "retryable error" {
				require.ErrorIs(t, err, unavailable)
			} else {
				require.ErrorContains(t, err, "panic: application panic")
			}
			require.Equal(t, tc.wantState, state)
		})
	}
}

func TestDispatchBatchDoesNotApplyAnUnresolvedBatch(t *testing.T) {
	const resolved, alias = "alice.example", "alias.example"
	b := &Batch{Items: []BatchItem{
		{Instance: resolved},
		{Instance: alias},
	}}
	var applied []string
	apply := func(_ *Batch, it *BatchItem) error {
		applied = append(applied, it.Instance)
		return nil
	}

	err := dispatchBatch(b, func(host string) string {
		if host == alias {
			panic(rabbitmq.ErrMalformed)
		}
		return host
	}, 1, apply)
	require.ErrorContains(t, err, RoutingKeyBatch+": instance resolver panic")
	require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Empty(t, applied, "the already resolved item might share an instance with the unresolved one")

	require.NoError(t, dispatchBatch(b, func(string) string { return resolved }, 1, apply))
	require.Equal(t, []string{resolved, alias}, applied)
}

func TestDispatchBatchLogsPanicAfterEarlierGroupError(t *testing.T) {
	oldHooks := logrus.StandardLogger().ReplaceHooks(make(logrus.LevelHooks))
	t.Cleanup(func() { logrus.StandardLogger().ReplaceHooks(oldHooks) })
	logs := logtest.NewGlobal()

	const failed, panicked = "failed.example", "panicked.example"
	unavailable := errors.New("instance temporarily unavailable")
	b := &Batch{Items: []BatchItem{{Instance: failed}, {Instance: panicked}}}
	err := dispatchBatch(b, func(host string) string { return host }, 1, func(_ *Batch, it *BatchItem) error {
		if it.Instance == failed {
			return unavailable
		}
		panic("application panic")
	})

	require.ErrorIs(t, err, unavailable)
	entries := logs.AllEntries()
	require.Len(t, entries, 1)
	require.Equal(t, logrus.ErrorLevel, entries[0].Level)
	require.Equal(t, panicked, entries[0].Data["domain"])
	require.Contains(t, entries[0].Message, "panic: application panic")
}
