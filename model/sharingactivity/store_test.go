package sharingactivity

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useRedis(t *testing.T) store {
	t.Helper()
	if testing.Short() {
		t.Skip("a redis is required for this test: test skipped due to the use of --short flag")
	}
	opt, err := redis.ParseURL("redis://localhost:6379/15")
	require.NoError(t, err)
	cli := redis.NewClient(opt)
	require.NoError(t, cli.Ping(context.Background()).Err())
	previous := config.GetConfig().SessionStorage
	config.GetConfig().SessionStorage = cli
	t.Cleanup(func() { config.GetConfig().SessionStorage = previous })
	st, _ := getStore()
	return st
}

var bob = capture.Actor{Name: `Bob "B" / Ünï`, Email: "bob@example.net", Domain: "bob.example.net"}

func eventOn(action capture.Action, actor capture.Actor, item capture.Item) capture.Event {
	return capture.Event{
		Action: action,
		Item:   item,
		Origin: capture.Origin{Actor: actor},
		Time:   time.Now(),
	}
}

func fileItem(id, dirID string) capture.Item {
	return capture.Item{ID: id, Type: consts.FileType, Name: id + ".txt", DirID: dirID, Mime: "text/plain", Class: "text"}
}

func TestStore(t *testing.T) {
	config.UseTestFile(t)
	st := useRedis(t)

	newWindow := func(t *testing.T) (count func(e capture.Event), take func() []*Row) {
		via := "test/" + utils.RandomString(10)
		window := formatWindow(time.Now())
		t.Cleanup(func() { _ = st.drop(via, window) })
		count = func(e capture.Event) {
			assert.NoError(t, st.count(via, window, newRow(e), time.Minute))
		}
		take = func() []*Row {
			rows, err := st.take(via, window)
			require.NoError(t, err)
			return rows
		}
		return count, take
	}

	t.Run("OpensOneWindowAtATime", func(t *testing.T) {
		via := "test/" + utils.RandomString(10)
		w, opened, err := st.open(via, "w1", time.Second)
		require.NoError(t, err)
		assert.Equal(t, "w1", w)
		assert.True(t, opened)

		w, opened, err = st.open(via, "w2", time.Second)
		require.NoError(t, err)
		assert.Equal(t, "w1", w)
		assert.False(t, opened)

		require.NoError(t, st.release(via, "w2"))
		w, opened, err = st.open(via, "w3", time.Second)
		require.NoError(t, err)
		assert.Equal(t, "w1", w)
		assert.False(t, opened)

		require.NoError(t, st.release(via, "w1"))
		w, opened, err = st.open(via, "w3", time.Second)
		require.NoError(t, err)
		assert.Equal(t, "w3", w)
		assert.True(t, opened)
	})

	t.Run("CountsPerActorActionAndItem", func(t *testing.T) {
		count, take := newWindow(t)
		file := fileItem("file", "dir")
		first := eventOn(capture.Opened, bob, file)
		first.Time = first.Time.Add(-time.Minute)
		last := eventOn(capture.Opened, bob, file)
		count(first)
		count(last)
		for range 3 {
			count(eventOn(capture.Downloaded, bob, file))
			count(eventOn(capture.Updated, capture.Actor{Anonymous: true}, file))
		}

		rows := take()
		require.Len(t, rows, 3)
		byAction := map[capture.Action]*Row{}
		for _, row := range rows {
			byAction[row.Action] = row
			assert.Equal(t, newItem(file), *row.Item)
			assert.Empty(t, row.Names)
		}
		opened := byAction[capture.Opened]
		assert.Equal(t, 1, opened.Count)
		assert.True(t, opened.LastAt.Equal(last.Time))
		assert.Equal(t, Actor{Name: bob.Name, Email: bob.Email, Domain: bob.Domain}, opened.Actor)
		assert.Equal(t, 3, byAction[capture.Downloaded].Count)
		assert.Equal(t, 1, byAction[capture.Updated].Count)
		assert.Equal(t, Actor{Anonymous: true}, byAction[capture.Updated].Actor)
	})

	t.Run("GroupsTheCreatedFilesOfAFolder", func(t *testing.T) {
		count, take := newWindow(t)
		count(eventOn(capture.Created, bob, capture.Item{ID: "dir", Type: consts.DirType, Name: "Photos", DirID: "root"}))
		for i := range 7 {
			count(eventOn(capture.Created, bob, fileItem(fmt.Sprintf("f%d", i), "dir")))
			count(eventOn(capture.Created, bob, fileItem("f0", "dir")))
		}

		rows := take()
		require.Len(t, rows, 2)
		folder, files := rows[0], rows[1]
		assert.Equal(t, consts.DirType, folder.Target)
		assert.Equal(t, "Photos", folder.Item.Name)
		assert.Equal(t, 1, folder.Count)
		assert.Empty(t, folder.Names)
		assert.Equal(t, consts.FileType, files.Target)
		assert.Equal(t, "dir", files.Item.ID)
		assert.Equal(t, 14, files.Count)
		assert.Equal(t, []string{"f0.txt", "f1.txt", "f2.txt", "f3.txt", "f4.txt"}, files.Names)
	})

	t.Run("BoundsTheWindow", func(t *testing.T) {
		count, take := newWindow(t)
		visitor := capture.Actor{Anonymous: true}
		const extra = 40
		var wg sync.WaitGroup
		for i := range maxEntries + extra {
			wg.Add(1)
			go func() {
				defer wg.Done()
				count(eventOn(capture.Opened, visitor, fileItem(fmt.Sprintf("f%d", i), "dir")))
			}()
		}
		wg.Wait()
		count(eventOn(capture.Created, bob, fileItem("new", "dir")))
		count(eventOn(capture.Created, bob, capture.Item{ID: "sub", Type: consts.DirType, Name: "Sub", DirID: "dir"}))

		rows := take()
		require.Len(t, rows, maxEntries+3)
		over := map[string]*Row{}
		for _, row := range rows {
			if row.Item == nil {
				over[string(row.Action)+" "+row.Target] = row
			}
		}
		require.Len(t, over, 3)
		assert.Equal(t, extra, over["opened file"].Count)
		assert.Equal(t, Actor{Anonymous: true}, over["opened file"].Actor)
		assert.Equal(t, 1, over["created file"].Count)
		assert.Empty(t, over["created file"].Names)
		assert.Equal(t, 1, over["created directory"].Count)
	})
}
