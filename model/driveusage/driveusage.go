// Package driveusage reports the drive usage of the instances of an
// organization to Twake Quota, on the quota exchange: once per window after
// a change, and again every day.
package driveusage

import (
	"context"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/redis/go-redis/v9"
)

const (
	defaultWindow = 5 * time.Minute
	// sweepEvery is how often every instance of an organization is reported
	// again.
	sweepEvery = 24 * time.Hour
	sweepKey   = "drive-usage:sweep"
)

// settings are the drive_usage settings of a context.
type settings struct {
	enabled bool
	window  time.Duration
}

func settingsOf(inst *instance.Instance) settings {
	contextSettings, _ := inst.SettingsContext()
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
	go listen(ctx, cli)
	go schedule(ctx, cli)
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
func listen(ctx context.Context, cli redis.UniversalClient) {
	sub := realtime.GetHub().SubscribeFirehose()
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-sub.Channel:
			if e.Verb == realtime.EventNotify {
				continue
			}
			if doctype := e.Doc.DocType(); doctype != consts.Files && doctype != consts.FilesVersions {
				continue
			}
			if err := scheduleReport(ctx, cli, e); err != nil {
				logger.WithDomain(e.Domain).WithNamespace("drive-usage").
					Warnf("Cannot schedule a report: %s", err)
			}
		}
	}
}

// scheduleReport opens a window on the instance of the event, unless one is
// open, and schedules its report at the end of the window. An instance that
// does not report is kept out for the default window, so that it is looked
// up once per window too.
func scheduleReport(ctx context.Context, cli redis.UniversalClient, e *realtime.Event) (err error) {
	key := "drive-usage:" + e.DBPrefix()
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
		Arguments:  s.window.String(),
	}, nil)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

func schedule(ctx context.Context, cli redis.UniversalClient) {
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
// looks.
//
// shortcut: a sweep that fails midway leaves the remaining instances to the
// next one, a day later. Keep a cursor if that shows up.
func sweep(ctx context.Context, cli redis.UniversalClient, broker job.Broker) error {
	due, err := cli.SetNX(ctx, sweepKey, 1, sweepEvery).Result()
	if err != nil || !due {
		return err
	}
	return instance.ForeachInstances(func(inst *instance.Instance) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.OrgID == "" || !settingsOf(inst).enabled {
			return nil
		}
		if _, err := broker.PushJob(inst, &job.JobRequest{WorkerType: WorkerReport}); err != nil {
			inst.Logger().WithNamespace("drive-usage").Warnf("Cannot push a report: %s", err)
		}
		return nil
	})
}
