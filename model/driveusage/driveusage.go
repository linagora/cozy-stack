// Package driveusage reports the drive usage of the instances of an
// organization to Twake Quota, on the quota exchange: once per window after
// a change, and again every day.
package driveusage

import (
	"context"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/redis/go-redis/v9"
)

const (
	defaultWindow = 5 * time.Minute
	// windowMargin: the Redis scheduler stores whole seconds and may fire up to
	// a second early, and the report must run once the window key has expired.
	windowMargin = 2 * time.Second
	// sweepEvery is how often every instance of an organization is reported
	// again.
	sweepEvery = 24 * time.Hour
	// sweepLease keeps the other stack processes out of a sweep under way:
	// one that stops midway is done again once it ends.
	sweepLease = time.Hour
	sweepKey   = "drive-usage:sweep"
)

// windowKey is the Redis key of the window open on an instance.
func windowKey(db prefixer.Prefixer) string {
	return "drive-usage:" + db.DBPrefix() + ":window"
}

// settings are the drive_usage settings of a context.
type settings struct {
	enabled bool
	window  time.Duration
}

func settingsOf(inst *instance.Instance) settings {
	// Not SettingsContext: it panics on a context that is not a map.
	contextSettings, _ := inst.GetFromContexts(config.GetConfig().Contexts)
	return parseSettings(contextSettings)
}

func parseSettings(contextSettings interface{}) settings {
	m, _ := contextSettings.(map[string]interface{})
	cfg, _ := m["drive_usage"].(map[string]interface{})
	enabled, _ := cfg["enabled"].(bool)
	return settings{enabled: enabled, window: durationOr(cfg["window"], defaultWindow)}
}

func durationOr(v interface{}, fallback time.Duration) time.Duration {
	s, _ := v.(string)
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return fallback
}

// Start reports the usage of the instances of the contexts that turn it on.
// The windows and the schedule are held in Redis, so that the stack processes
// share them: without Redis, or when no context turns it on, it does nothing.
func Start() utils.Shutdowner {
	cli := config.GetConfig().SessionStorage
	if cli == nil || !anyEnabled() {
		return utils.NopShutdown
	}
	ctx, cancel := context.WithCancel(context.Background())
	go listen(ctx, cli, realtime.GetHub().SubscribeFirehose())
	go runSweeps(ctx, cli)
	return stopper(cancel)
}

type stopper context.CancelFunc

func (s stopper) Shutdown(context.Context) error {
	s()
	return nil
}

func anyEnabled() bool {
	for _, contextSettings := range config.GetConfig().Contexts {
		if parseSettings(contextSettings).enabled {
			return true
		}
	}
	return false
}

// listen reads the changes of the files and their old versions made by this
// stack process.
func listen(ctx context.Context, cli redis.UniversalClient, sub *realtime.Subscriber) {
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-sub.Channel:
			if !changesUsage(e) {
				continue
			}
			if err := scheduleReport(ctx, cli, e); err != nil {
				logger.WithDomain(e.Domain).WithNamespace("drive-usage").
					Warnf("Cannot schedule a report: %s", err)
			}
		}
	}
}

// changesUsage tells whether an event can change a figure of the report: the
// bytes of a file or of an old version, or a file going in or out of the
// trash. A document of an unknown shape counts as a change.
func changesUsage(e *realtime.Event) bool {
	if e.Verb == realtime.EventNotify {
		return false
	}
	update := e.Verb == realtime.EventUpdate
	switch doc := e.Doc.(type) {
	case *vfs.DirDoc:
		return false
	case *vfs.FileDoc:
		old, ok := e.OldDoc.(*vfs.FileDoc)
		return !update || !ok || old.ByteSize != doc.ByteSize || old.Trashed != doc.Trashed
	case *vfs.Version:
		old, ok := e.OldDoc.(*vfs.Version)
		return !update || !ok || old.ByteSize != doc.ByteSize
	}
	doctype := e.Doc.DocType()
	return doctype == consts.Files || doctype == consts.FilesVersions
}

// scheduleReport opens a window on the instance of the event, unless one is
// open, and schedules its report just after the end of the window. An
// instance that does not report is kept out for the default window, so that
// it is looked up once per window too.
func scheduleReport(ctx context.Context, cli redis.UniversalClient, e *realtime.Event) (err error) {
	key := windowKey(e)
	opened, err := cli.SetNX(ctx, key, 1, defaultWindow).Result()
	if err != nil || !opened {
		return err
	}
	// A window left open with no report would hold back its changes until
	// the daily report. Not canceled, so it is closed on shutdown too.
	defer func() {
		if err != nil {
			cli.Del(context.WithoutCancel(ctx), key)
		}
	}()
	inst, err := instance.Get(e.Domain)
	if err != nil {
		return err
	}
	s := settingsOf(inst)
	if !s.enabled || inst.OrgID == "" {
		return nil
	}
	if err := cli.Expire(ctx, key, s.window).Err(); err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: WorkerReport,
		Arguments:  (s.window + windowMargin).String(),
	}, nil)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

// runSweeps checks every minute whether the daily sweep is due.
func runSweeps(ctx context.Context, cli redis.UniversalClient) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := sweep(ctx, cli, job.System()); err != nil && ctx.Err() == nil {
				logger.WithNamespace("drive-usage").
					Warnf("Cannot schedule the reports: %s", err)
			}
		}
	}
}

// sweep pushes a report for every instance of an organization in a context
// that turns the reports on, once a day, for the first stack process that
// looks. The claim lasts a day only once every instance is pushed: the reports
// are absolute, so a sweep done again after a failure is harmless.
func sweep(ctx context.Context, cli redis.UniversalClient, broker job.Broker) error {
	due, err := cli.SetNX(ctx, sweepKey, 1, sweepLease).Result()
	if err != nil || !due {
		return err
	}
	var pushErr error
	err = instance.ForeachInstances(func(inst *instance.Instance) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.OrgID == "" || !settingsOf(inst).enabled {
			return nil
		}
		if _, err := broker.PushJob(inst, &job.JobRequest{WorkerType: WorkerReport}); err != nil {
			inst.Logger().WithNamespace("drive-usage").Warnf("Cannot push a report: %s", err)
			if pushErr == nil {
				pushErr = err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Left on its lease, so the sweep is done again within the hour.
	if pushErr != nil {
		return pushErr
	}
	return cli.Set(ctx, sweepKey, 1, sweepEvery).Err()
}
