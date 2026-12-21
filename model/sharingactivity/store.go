package sharingactivity

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/redis/go-redis/v9"
)

// maxEntries is the number of actors, actions and items told apart in a
// window. A visitor who opens thousands of files must decide neither the size
// of the window nor the one of the document.
const maxEntries = 500

// maxNames is the number of file names kept per actor and folder.
const maxNames = 5

// keepCounts bounds how long counts that no flush took stay in Redis.
const keepCounts = 24 * time.Hour

// store holds the rows of each window in a Redis hash. The open window of a
// sharing or link is a key that expires with the window, so no command has to
// close it.
type store struct {
	c   redis.UniversalClient
	ctx context.Context
}

// getStore returns false when the Stack has no Redis: nothing is counted.
func getStore() (store, bool) {
	cli := config.GetConfig().SessionStorage
	return store{cli, context.Background()}, cli != nil
}

func openKey(via string) string {
	return "sharing-activity:" + via + ":window"
}

func rowsKey(via, window string) string {
	return "sharing-activity:" + via + ":" + window
}

// open returns the open window of the sharing or link, or opens one at start
// when there is none. It tells whether it opened it: the caller then schedules
// its flush.
func (s store) open(via, start string, length time.Duration) (string, bool, error) {
	for {
		opened, err := s.c.SetNX(s.ctx, openKey(via), start, length).Result()
		if err != nil || opened {
			return start, opened, err
		}
		window, err := s.c.Get(s.ctx, openKey(via)).Result()
		// The window can end between the two commands.
		if !errors.Is(err, redis.Nil) {
			return window, false, err
		}
	}
}

var luaRelease = redis.NewScript(`
if redis.call("get", KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call("del", KEYS[1])`)

// release closes the window before its end, unless another one is open.
func (s store) release(via, window string) error {
	return luaRelease.Run(s.ctx, s.c, []string{openKey(via)}, window).Err()
}

// luaCount adds a row to a window, or counts it in the same row when there is
// one. The limit of the window is checked in the same step, so that concurrent
// requests cannot exceed it: over it, the row without an item is counted.
var luaCount = redis.NewScript(`
local field, row, sums = ARGV[1], ARGV[2], ARGV[5] == "1"
local stored = redis.call("hget", KEYS[1], field)
if not stored and redis.call("hlen", KEYS[1]) >= tonumber(ARGV[6]) then
  field, row, sums = ARGV[3], ARGV[4], true
  stored = redis.call("hget", KEYS[1], field)
end
if stored then
  local old, new = cjson.decode(stored), cjson.decode(row)
  old.last_at = new.last_at
  if sums then old.count = old.count + 1 end
  if new.names and #old.names < tonumber(ARGV[7]) then
    local known = false
    for _, name in ipairs(old.names) do known = known or name == new.names[1] end
    if not known then table.insert(old.names, new.names[1]) end
  end
  row = cjson.encode(old)
end
redis.call("hset", KEYS[1], field, row)
return redis.call("pexpire", KEYS[1], ARGV[8])`)

func (s store) count(via, window string, row *Row, length time.Duration) error {
	over := *row
	over.Item, over.Names = nil, nil
	var args []interface{}
	for _, r := range []*Row{row, &over} {
		value, err := json.Marshal(r)
		if err != nil {
			return err
		}
		args = append(args, r.field(), value)
	}
	sums := "0"
	if row.Action == capture.Created || row.Action == capture.Downloaded {
		sums = "1"
	}
	args = append(args, sums, maxEntries, maxNames, (length + keepCounts).Milliseconds())
	return luaCount.Run(s.ctx, s.c, []string{rowsKey(via, window)}, args...).Err()
}

// field identifies the row in its window.
func (r *Row) field() string {
	itemID := ""
	if r.Item != nil {
		itemID = r.Item.ID
	}
	field, _ := json.Marshal([]interface{}{r.Actor, r.Action, r.Target, itemID})
	return string(field)
}

// take returns the rows of the window, the oldest first. Taking it again
// returns the same rows, until drop.
func (s store) take(via, window string) ([]*Row, error) {
	values, err := s.c.HVals(s.ctx, rowsKey(via, window)).Result()
	if err != nil {
		return nil, err
	}
	rows := make([]*Row, len(values))
	for i, value := range values {
		if err := json.Unmarshal([]byte(value), &rows[i]); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(rows, func(a, b *Row) int { return a.LastAt.Compare(b.LastAt) })
	return rows, nil
}

func (s store) drop(via, window string) error {
	return s.c.Del(s.ctx, rowsKey(via, window)).Err()
}
