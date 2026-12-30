package pointer

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func TestByInstance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const alias, other, canonical = "alias.example", "other.example", "alice.example"
		items := []BatchItem{
			{Instance: alias, Op: OpEnsure, DocExternalID: "doc"},
			{Instance: other, Op: OpEnsure, DocExternalID: "doc"},
			{Instance: canonical, Op: OpRemove, DocExternalID: "doc"},
			{Instance: other, Op: OpTrash, DocExternalID: "doc"},
		}
		releaseAlias := make(chan struct{})
		releaseOther := make(chan struct{})
		started := make(chan string, len(items))
		done := make(chan struct{})
		var groups [][]*BatchItem
		var err error
		go func() {
			defer close(done)
			groups, err = byInstance(items, func(domain string) (string, error) {
				started <- domain
				switch domain {
				case alias:
					<-releaseAlias
					return canonical, nil
				case other:
					<-releaseOther
				}
				return domain, nil
			}, 2)
		}()

		synctest.Wait()
		first := make([]string, 0, len(started))
		for len(started) > 0 {
			first = append(first, <-started)
		}
		close(releaseOther)
		synctest.Wait()
		remaining := make([]string, 0, len(started))
		for len(started) > 0 {
			remaining = append(remaining, <-started)
		}
		close(releaseAlias)

		<-done
		require.NoError(t, err)
		require.ElementsMatch(t, []string{alias, other}, first)
		require.Equal(t, []string{canonical}, remaining)
		require.Equal(t, [][]*BatchItem{{&items[0], &items[2]}, {&items[1], &items[3]}}, groups)
	})
}
