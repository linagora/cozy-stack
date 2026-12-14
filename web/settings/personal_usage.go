package settings

import (
	"errors"
	"net/http"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

type apiPersonalUsage struct {
	Used  int64 `json:"used,string"`
	Quota int64 `json:"quota,string,omitempty"`
}

func (j *apiPersonalUsage) ID() string                             { return consts.PersonalUsageID }
func (j *apiPersonalUsage) Rev() string                            { return "" }
func (j *apiPersonalUsage) DocType() string                        { return consts.Settings }
func (j *apiPersonalUsage) Clone() couchdb.Doc                     { return j }
func (j *apiPersonalUsage) SetID(_ string)                         {}
func (j *apiPersonalUsage) SetRev(_ string)                        {}
func (j *apiPersonalUsage) Relationships() jsonapi.RelationshipMap { return nil }
func (j *apiPersonalUsage) Included() []jsonapi.Object             { return nil }
func (j *apiPersonalUsage) Links() *jsonapi.LinksList {
	return &jsonapi.LinksList{Self: "/settings/personal-usage"}
}

// Settings objects permissions are only on ID
func (j *apiPersonalUsage) Fetch(field string) []string { return nil }

// personalUsage returns the member's personal limit and usage across the apps,
// from their Twake Quota state. GET /settings/disk-usage keeps the figures of
// the instance only.
func (h *HTTPHandler) personalUsage(c echo.Context) error {
	var result apiPersonalUsage
	if err := middlewares.Allow(c, permission.GET, &result); err != nil {
		return err
	}

	inst := middlewares.GetInstance(c)
	states := inst.FollowedQuotaStates()
	if states == nil || states.Member == nil {
		return jsonapi.NotFound(errors.New("the instance follows no Twake Quota member state"))
	}
	usage, err := inst.PersonalUsage()
	if couchdb.IsNotFoundError(err) {
		return jsonapi.NotFound(errors.New("the instance has no Twake Quota member usage"))
	}
	if err != nil {
		return err
	}
	result.Used, result.Quota = usage.Used, states.Member.Limit
	return jsonapi.Data(c, http.StatusOK, &result, nil)
}
