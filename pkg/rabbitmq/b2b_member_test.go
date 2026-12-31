package rabbitmq_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/cloudery"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	cscommon "github.com/cozy/cozy-stack/model/settings/common"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// Let a competing writer finish just before the handler takes the lock.
type beforeEmailLock struct {
	lock.Getter
	key    string
	before func()
}

func (l *beforeEmailLock) LongOperation(db prefixer.Prefixer, name string) lock.ErrorLocker {
	if db.DBPrefix()+"/"+name == l.key && l.before != nil {
		before := l.before
		l.before = nil
		before()
	}
	return l.Getter.LongOperation(db, name)
}

func TestB2BMemberUpdatedChangesTheEmail(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	var mu sync.Mutex
	clouderyEmails := map[string][]string{}
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if uuid, ok := strings.CutPrefix(r.URL.Path, "/api/v1/instances/"); ok && r.Method == http.MethodPut {
			var body struct{ Email string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			clouderyEmails[uuid] = append(clouderyEmails[uuid], body.Email)
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(manager.Close)
	conf := config.GetConfig()
	beforeLock := func(t *testing.T, db prefixer.Prefixer, name string, before func()) {
		t.Helper()
		original := conf.Lock
		conf.Lock = &beforeEmailLock{Getter: original, key: db.DBPrefix() + "/" + name, before: before}
		t.Cleanup(func() { conf.Lock = original })
	}
	oldClouderies := conf.Clouderies
	conf.Clouderies = map[string]config.ClouderyConfig{
		config.DefaultInstanceContext: {API: config.ClouderyAPI{URL: manager.URL, Token: "fixture"}},
	}
	cloudery.Init(conf.Clouderies)
	t.Cleanup(func() {
		conf.Clouderies = oldClouderies
		cloudery.Init(oldClouderies)
	})
	emailsToldTo := func(inst *instance.Instance) []string {
		mu.Lock()
		defer mu.Unlock()
		return clouderyEmails[inst.UUID]
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mail := func(name string) string { return name + "-" + suffix + "@acme.example" }
	newInstance := func(t *testing.T, name, email string) *instance.Instance {
		t.Helper()
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain: name + "-" + suffix + ".b2b.localhost", Email: email, UUID: "uuid-" + name + "-" + suffix,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		require.Equal(t, email, inst.Email)
		return inst
	}
	at := func(minutes int) string {
		return time.Date(2026, 6, 30, 10, minutes, 0, 0, time.UTC).Format(time.RFC3339Nano)
	}
	handle := func(t *testing.T, inst *instance.Instance, previous, email, timestamp string) error {
		t.Helper()
		body, err := json.Marshal(rabbitmq.B2BMemberUpdatedMessage{
			UUID: "uuid-" + suffix, Email: email, PreviousEmail: previous,
			WorkspaceURL: "https://" + inst.Domain, Timestamp: timestamp,
		})
		require.NoError(t, err)
		return rabbitmq.NewB2BMemberUpdatedHandler().Handle(t.Context(), amqp.Delivery{
			RoutingKey: rabbitmq.RoutingKeyB2BMemberUpdated, Body: body,
		})
	}
	emailsOf := func(t *testing.T, inst *instance.Instance) (string, string) {
		t.Helper()
		fresh, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		settings, err := fresh.SettingsEMail()
		require.NoError(t, err)
		return fresh.Email, settings
	}

	t.Run("ChangesTheEmailOfTheInstance", func(t *testing.T) {
		inst := newInstance(t, "alice", mail("alice"))
		require.NoError(t, handle(t, inst, mail("alice"), mail("alice.b"), at(1)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("alice.b"), email)
		require.Equal(t, mail("alice.b"), settings)
		fresh, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		require.NotNil(t, fresh.EmailChangedAt)
		require.Equal(t, at(1), fresh.EmailChangedAt.UTC().Format(time.RFC3339Nano))
		require.Equal(t, []string{mail("alice.b")}, emailsToldTo(inst), "the cloudery learns it from the stack")
	})

	t.Run("AChangeAlreadyMadeByAnAdminKeepsItsDate", func(t *testing.T) {
		inst := newInstance(t, "kate", mail("kate"))
		require.NoError(t, instance.SetEmail(inst, mail("kate.b")))
		require.NoError(t, handle(t, inst, mail("kate"), mail("kate.b"), at(2)))
		require.NoError(t, handle(t, inst, mail("kate.b"), mail("kate.c"), at(1)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("kate.b"), email, "the older change is dropped")
		require.Equal(t, mail("kate.b"), settings)
	})

	t.Run("IgnoresAnUpdateWithoutAChangeOfEmail", func(t *testing.T) {
		inst := newInstance(t, "bob", mail("bob"))
		require.NoError(t, handle(t, inst, "", mail("bob.b"), at(1)))
		require.NoError(t, handle(t, inst, mail("bob"), "", at(2)))
		require.NoError(t, handle(t, inst, mail("bob"), "  "+mail("BOB")+" ", at(3)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("bob"), email)
		require.Equal(t, mail("bob"), settings)
	})

	// An ordinary update of a member, or a new email of a member without an
	// instance (the directory names no workspace until one is provisioned),
	// never holds the queue: it is acknowledged before any instance is looked
	// for.
	t.Run("AnUpdateWithNothingToChangeIsAckedAtOnce", func(t *testing.T) {
		start := time.Now()
		for _, body := range []string{
			`{"uuid":"u","email":"` + mail("nobody") + `"}`,
			`{"email":"` + mail("nobody") + `","previousEmail":"` + mail("NOBODY") + `","workspaceUrl":"https://nobody.b2b.localhost"}`,
			`{"email":"` + mail("nobody.b") + `","previousEmail":"` + mail("nobody") + `","timestamp":"` + at(1) + `"}`,
		} {
			require.NoError(t, rabbitmq.NewB2BMemberUpdatedHandler().Handle(t.Context(), amqp.Delivery{Body: []byte(body)}))
		}
		require.Less(t, time.Since(start), time.Second, "none of them waits")
	})

	t.Run("TheSameMessageTwiceChangesOnce", func(t *testing.T) {
		inst := newInstance(t, "carol", mail("carol"))
		require.NoError(t, handle(t, inst, mail("carol"), mail("carol.b"), at(1)))
		require.NoError(t, handle(t, inst, mail("carol.b"), mail("carol.c"), at(2)))
		require.NoError(t, handle(t, inst, mail("carol"), mail("carol.b"), at(1)))
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("carol.c"), email)
		require.Equal(t, []string{mail("carol.b"), mail("carol.c")}, emailsToldTo(inst), "the replay does not tell the cloudery")
	})

	t.Run("TwoChangesOutOfOrderEndOnTheLast", func(t *testing.T) {
		inst := newInstance(t, "dave", mail("dave"))
		require.NoError(t, handle(t, inst, mail("dave.b"), mail("dave.c"), at(2)))
		require.NoError(t, handle(t, inst, mail("dave"), mail("dave.b"), at(1)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("dave.c"), email)
		require.Equal(t, mail("dave.c"), settings)
	})

	t.Run("AChangeBackIsApplied", func(t *testing.T) {
		inst := newInstance(t, "erin", mail("erin"))
		require.NoError(t, handle(t, inst, mail("erin"), mail("erin.b"), at(1)))
		require.NoError(t, handle(t, inst, mail("erin.b"), mail("erin"), at(2)))
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("erin"), email)
	})

	t.Run("AnUnknownInstanceIsSentBack", func(t *testing.T) {
		body, err := json.Marshal(rabbitmq.B2BMemberUpdatedMessage{
			Email: mail("nobody.b"), PreviousEmail: mail("nobody"),
			WorkspaceURL: "https://nobody-" + suffix + ".b2b.localhost", Timestamp: at(1),
		})
		require.NoError(t, err)
		start := time.Now()
		err = rabbitmq.NewB2BMemberUpdatedHandler().Handle(t.Context(), amqp.Delivery{Body: body})
		require.Error(t, err)
		require.False(t, errors.Is(err, rabbitmq.ErrMalformed), "another stack may hold it")
		require.GreaterOrEqual(t, time.Since(start), time.Second, "it waits before it goes back")
	})

	t.Run("AMessageWithoutADateIsMalformed", func(t *testing.T) {
		inst := newInstance(t, "fred", mail("fred"))
		err := handle(t, inst, mail("fred"), mail("fred.b"), "yesterday")
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("fred"), email)
	})

	t.Run("AnEmailHeldByAnotherInstanceIsSentBackUntilReleased", func(t *testing.T) {
		inst := newInstance(t, "gina", mail("gina"))
		other := newInstance(t, "hugo", mail("hugo"))
		err := handle(t, inst, mail("gina"), mail("hugo"), at(1))
		require.Error(t, err)
		require.False(t, errors.Is(err, rabbitmq.ErrMalformed), "the other one may be changing too")
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("gina"), email, "nothing written")
		require.Equal(t, mail("gina"), settings, "nothing written")

		require.NoError(t, handle(t, other, mail("hugo"), mail("hugo.b"), at(1)))
		require.NoError(t, handle(t, inst, mail("gina"), mail("hugo"), at(1)))
		email, _ = emailsOf(t, inst)
		require.Equal(t, mail("hugo"), email)
	})

	t.Run("AnEmailTakenInTheMeantimeSendsTheChangeBack", func(t *testing.T) {
		inst := newInstance(t, "jane", mail("jane"))
		other := newInstance(t, "kurt", mail("kurt"))
		beforeLock(t, prefixer.GlobalPrefixer, "instance-email/"+mail("shared"), func() {
			require.NoError(t, instance.SetEmail(other, mail("shared")))
		})
		err := handle(t, inst, mail("jane"), mail("SHARED"), at(1))
		require.ErrorIs(t, err, instance.ErrEmailTaken)
		require.False(t, errors.Is(err, rabbitmq.ErrMalformed), "the change may pass later")
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("jane"), email)
		require.Equal(t, mail("jane"), settings)
		require.Empty(t, emailsToldTo(inst))
		fresh, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		require.Nil(t, fresh.EmailChangedAt)
	})

	t.Run("AReplayFinishesAChangeStoppedAfterTheSettings", func(t *testing.T) {
		inst := newInstance(t, "ines", mail("ines"))
		settings, err := inst.SettingsDocument()
		require.NoError(t, err)
		settings.M["email"] = mail("ines.b")
		require.NoError(t, couchdb.UpdateDoc(inst, settings))

		require.NoError(t, handle(t, inst, mail("ines"), mail("ines.b"), at(1)))
		email, stored := emailsOf(t, inst)
		require.Equal(t, mail("ines.b"), email)
		require.Equal(t, mail("ines.b"), stored)
		fresh, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		require.NotNil(t, fresh.EmailChangedAt)
		require.Empty(t, emailsToldTo(inst), "the settings were saved already: the cloudery is not told again")
	})

	t.Run("AnOrganizationInstanceIsAckedUntouched", func(t *testing.T) {
		orgID := "acme" + suffix
		org, err := lifecycle.Create(&lifecycle.Options{
			Domain: orgID + ".b2b.localhost", OrgID: orgID, UUID: "uuid-org-" + suffix,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(org.Domain) })
		require.True(t, org.IsOrganizationInstance())
		_, before := emailsOf(t, org)

		require.NoError(t, handle(t, org, mail("org"), mail("org.b"), at(1)))
		_, settings := emailsOf(t, org)
		require.Equal(t, before, settings)
		require.Empty(t, emailsToldTo(org))
	})

	t.Run("ADateFarAheadIsMalformed", func(t *testing.T) {
		inst := newInstance(t, "liam", mail("liam"))
		ahead := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
		require.ErrorIs(t, handle(t, inst, mail("liam"), mail("liam.b"), ahead), rabbitmq.ErrMalformed)
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("liam"), email)
		soon := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
		require.NoError(t, handle(t, inst, mail("liam"), mail("liam.b"), soon), "a clock a little ahead is fine")
	})

	t.Run("KeepsTheCaseOfTheEmail", func(t *testing.T) {
		inst := newInstance(t, "mia", mail("mia"))
		cased := "  Mia.B-" + suffix + "@Acme.example "
		require.NoError(t, handle(t, inst, mail("mia"), cased, at(1)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, strings.ToLower(strings.TrimSpace(cased)), email)
		require.Equal(t, strings.TrimSpace(cased), settings)
		require.Equal(t, []string{strings.TrimSpace(cased)}, emailsToldTo(inst))
	})

	t.Run("UserCreatedRechecksTheEmailAfterWaitingForTheMemberChange", func(t *testing.T) {
		inst := newInstance(t, "sara", mail("sara"))
		beforeLock(t, inst, "directory-email", func() {
			require.NoError(t, handle(t, inst, mail("sara"), mail("sara.b"), at(2)))
		})
		body, err := json.Marshal(rabbitmq.UserCreatedMessage{
			TwakeID: "sara", WorkplaceFqdn: inst.Domain, InternalEmail: mail("sara"),
			MatrixID: "@sara:acme.example", Timestamp: time.Date(2026, 6, 30, 10, 1, 0, 0, time.UTC).UnixMilli(),
		})
		require.NoError(t, err)
		require.NoError(t, rabbitmq.NewUserCreatedHandler().Handle(t.Context(), amqp.Delivery{Body: body}))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("sara.b"), email)
		require.Equal(t, mail("sara.b"), settings)
		doc, err := inst.SettingsDocument()
		require.NoError(t, err)
		require.Equal(t, "@sara:acme.example", doc.M["matrix_id"])
		require.Equal(t, []string{mail("sara.b")}, emailsToldTo(inst))
	})

	t.Run("MemberChangeRechecksTheEmailAfterWaitingForCreation", func(t *testing.T) {
		inst := newInstance(t, "sam", mail("sam"))
		beforeLock(t, inst, "directory-email", func() {
			body, err := json.Marshal(rabbitmq.UserCreatedMessage{
				TwakeID: "sam", WorkplaceFqdn: inst.Domain, InternalEmail: mail("sam.c"),
				Timestamp: time.Date(2026, 6, 30, 10, 2, 0, 0, time.UTC).UnixMilli(),
			})
			require.NoError(t, err)
			require.NoError(t, rabbitmq.NewUserCreatedHandler().Handle(t.Context(), amqp.Delivery{Body: body}))
		})
		require.NoError(t, handle(t, inst, mail("sam"), mail("sam.b"), at(1)))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("sam.c"), email)
		require.Equal(t, mail("sam.c"), settings)
		require.Empty(t, emailsToldTo(inst))
	})

	t.Run("AReplayedUserCreatedKeepsTheChangedEmail", func(t *testing.T) {
		inst := newInstance(t, "noah", mail("noah"))
		require.NoError(t, handle(t, inst, mail("noah"), mail("noah.b"), at(1)))
		created := func(timestamp int64) error {
			body, err := json.Marshal(rabbitmq.UserCreatedMessage{
				TwakeID: "noah-" + suffix, WorkplaceFqdn: inst.Domain,
				InternalEmail: mail("noah"), Timestamp: timestamp,
			})
			require.NoError(t, err)
			return rabbitmq.NewUserCreatedHandler().Handle(t.Context(), amqp.Delivery{Body: body})
		}
		require.NoError(t, created(time.Date(2026, 6, 30, 9, 0, 0, 0, time.UTC).UnixMilli()))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("noah.b"), email, "an older user.created is dropped")
		require.Equal(t, mail("noah.b"), settings)
		require.NoError(t, created(0))
		email, settings = emailsOf(t, inst)
		require.Equal(t, mail("noah.b"), email, "a user.created without a date is dropped")
		require.Equal(t, mail("noah.b"), settings)
		require.NoError(t, created(time.Date(2026, 6, 30, 10, 2, 0, 0, time.UTC).UnixMilli()))
		email, _ = emailsOf(t, inst)
		require.Equal(t, mail("noah"), email, "a newer user.created is applied")
	})

	t.Run("AUserCreatedFarAheadSavesNoDate", func(t *testing.T) {
		inst := newInstance(t, "olga", mail("olga"))
		require.NoError(t, handle(t, inst, mail("olga"), mail("olga.b"), at(1)))
		body, err := json.Marshal(rabbitmq.UserCreatedMessage{
			TwakeID: "olga-" + suffix, WorkplaceFqdn: inst.Domain,
			InternalEmail: mail("olga"), Timestamp: time.Now().Add(time.Hour).UnixMilli(),
		})
		require.NoError(t, err)
		require.NoError(t, rabbitmq.NewUserCreatedHandler().Handle(t.Context(), amqp.Delivery{Body: body}))
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("olga.b"), email, "its date is not trusted, so it does not replace a dated change")
		require.NoError(t, handle(t, inst, mail("olga.b"), mail("olga.c"), at(2)))
		email, _ = emailsOf(t, inst)
		require.Equal(t, mail("olga.c"), email, "a later change of the directory still applies")
	})

	t.Run("TheDateOfTheEmailNeverGoesBack", func(t *testing.T) {
		inst := newInstance(t, "paul", mail("paul"))
		require.NoError(t, handle(t, inst, mail("paul"), mail("paul.b"), at(2)))
		fresh, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		// The settings went on to another email the instance could not take.
		older, err := time.Parse(time.RFC3339Nano, at(1))
		require.NoError(t, err)
		require.NoError(t, instance.SetEmailAt(fresh, mail("paul.c"), older))
		fresh, err = lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		require.Equal(t, mail("paul.c"), fresh.Email)
		require.Equal(t, at(2), fresh.EmailChangedAt.UTC().Format(time.RFC3339Nano))
	})

	t.Run("AReplayRunsTheHookAgain", func(t *testing.T) {
		inst := newInstance(t, "jack", mail("jack"))
		calls := 0
		instance.OnEmailChanged = func(changed *instance.Instance) error {
			if changed.Domain != inst.Domain {
				return nil
			}
			calls++
			if calls == 1 {
				return errors.New("no job")
			}
			return nil
		}
		t.Cleanup(func() { instance.OnEmailChanged = nil })

		require.Error(t, handle(t, inst, mail("jack"), mail("jack.b"), at(1)))
		// The email and its date are saved before the hook: a replay is not
		// newer, and would be dropped without the hook run again.
		saved, err := lifecycle.GetInstance(inst.Domain)
		require.NoError(t, err)
		require.Equal(t, mail("jack.b"), saved.Email)
		require.Equal(t, at(1), saved.EmailChangedAt.UTC().Format(time.RFC3339Nano))
		require.NoError(t, handle(t, inst, mail("jack"), mail("jack.b"), at(1)))
		require.Equal(t, 2, calls, "the replay runs the hook again")
		require.NoError(t, handle(t, inst, mail("jack"), mail("jack.b"), at(1)))
		require.Equal(t, 3, calls, "a replay after a success runs it again, which is harmless")
		email, _ := emailsOf(t, inst)
		require.Equal(t, mail("jack.b"), email)
	})

	t.Run("AFailedHookStillUpdatesTheCommonSettings", func(t *testing.T) {
		// Created before the common settings are on: the change creates them.
		inst := newInstance(t, "kim", mail("kim"))
		var told []string
		oldDo := cscommon.DoCommonHTTP
		cscommon.DoCommonHTTP = func(method, urlStr, token string, body []byte) error {
			told = append(told, string(body))
			return nil
		}
		oldCommon := conf.CommonSettings
		conf.CommonSettings = map[string]config.CommonSettings{
			config.DefaultInstanceContext: {URL: "http://common.example", Token: "fixture"},
		}
		t.Cleanup(func() {
			cscommon.DoCommonHTTP = oldDo
			conf.CommonSettings = oldCommon
		})
		instance.OnEmailChanged = func(*instance.Instance) error { return errors.New("no job") }
		t.Cleanup(func() { instance.OnEmailChanged = nil })

		require.Error(t, handle(t, inst, mail("kim"), mail("kim.b"), at(1)))
		require.NotEmpty(t, told, "the common settings are told")
		require.Contains(t, told[len(told)-1], mail("kim.b"))
		email, settings := emailsOf(t, inst)
		require.Equal(t, mail("kim.b"), email)
		require.Equal(t, mail("kim.b"), settings)
	})
}
