package jsonapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
)

func TestBindNullInput(t *testing.T) {
	for _, body := range []string{"null", `{"data":[null]}`} {
		_, err := BindCompound(strings.NewReader(body))
		assert.Equal(t, BadJSON(), err)
	}
	_, err := BindRelations(httptest.NewRequest(http.MethodPost, "/", strings.NewReader("null")))
	assert.Equal(t, BadJSON(), err)
}

type errorAttrs struct{ err error }

func (a *errorAttrs) UnmarshalJSON([]byte) error { return a.err }

func TestBindMalformed(t *testing.T) {
	var attrs struct {
		Name string `json:"name"`
	}
	for _, body := range []string{"", "[]", `{"data":"x"}`, `{"data":{"attributes":{"name":1}}}`} {
		_, err := Bind(strings.NewReader(body), &attrs)
		assert.Equal(t, BadJSON(), err, body)
		_, err = BindResponse(strings.NewReader(body), &attrs)
		assert.Error(t, err, body)
		assert.NotEqual(t, BadJSON(), err, body)
	}
	for _, body := range []string{"", "[]", `{"data":"x"}`} {
		_, err := BindCompound(strings.NewReader(body))
		assert.Equal(t, BadJSON(), err, body)
	}

	// The errors of a custom decoder that have a status are kept.
	for _, precise := range []error{
		InvalidAttribute("name", errors.New("must be a boolean")),
		echo.NewHTTPError(http.StatusBadRequest, "bad scope"),
	} {
		_, err := Bind(strings.NewReader(`{"data":{"attributes":{}}}`), &errorAttrs{precise})
		assert.Equal(t, precise, err)
	}
	_, err := Bind(strings.NewReader(`{"data":{"attributes":{}}}`), &errorAttrs{errors.New("other")})
	assert.Equal(t, BadJSON(), err)
}

func TestBindRelationsMalformed(t *testing.T) {
	for _, body := range []string{
		`{`,
		`{"data":"x"}`,
		`{"data":[{"type":"","id":""}]}`,
		`{"data":{"type":"io.cozy.photos.albums","id":""}}`,
		`{"data":[{"type":"io.cozy.photos.albums","id":"a"},{"id":"b"}]}`,
		`{"data":{"type":"io.cozy.photos.albums","id":"a"}} {"data":`,
	} {
		_, err := BindRelations(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		assert.Equal(t, BadJSON(), err, body)
	}
	refs, err := BindRelations(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"data":{"type":"io.cozy.photos.albums","id":"a"}}`+" \n")))
	assert.NoError(t, err)
	assert.Equal(t, []couchdb.DocReference{{Type: "io.cozy.photos.albums", ID: "a"}}, refs)

	// Only the removal binder accepts an explicit incomplete identifier, for a
	// reference stored by an older version; a null member is still refused.
	empty := `{"data":[{"type":"","id":""}]}`
	_, err = BindRelations(httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(empty)))
	assert.Equal(t, BadJSON(), err)
	refs, err = BindRelationsToRemove(httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(empty)))
	assert.NoError(t, err)
	assert.Equal(t, []couchdb.DocReference{{}}, refs)
	_, err = BindRelationsToRemove(httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(`{"data":[null]}`)))
	assert.Equal(t, BadJSON(), err)

	// The type of a target file can be omitted, but not its id.
	refs, err = BindFileTargets(httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(`{"data":[{"id":"a"}]}`)))
	assert.NoError(t, err)
	assert.Equal(t, []couchdb.DocReference{{ID: "a"}}, refs)
	for _, body := range []string{empty, `{"data":{"type":"io.cozy.files"}}`, `{"data":[null]}`} {
		_, err = BindFileTargets(httptest.NewRequest(http.MethodDelete, "/", strings.NewReader(body)))
		assert.Equal(t, BadJSON(), err, body)
	}
}

func TestJsonapi(t *testing.T) {
	config.UseTestFile(t)

	router := echo.New()
	router.GET("/foos/courge", func(c echo.Context) error {
		courge := &Foo{FID: "courge", FRev: "1-abc", Bar: "baz"}
		return Data(c, 200, courge, nil)
	})

	router.GET("/paginated", func(c echo.Context) error {
		cursor, err := ExtractPaginationCursor(c, 13, 1000)
		if err != nil {
			return err
		}

		if c2, ok := cursor.(*couchdb.SkipCursor); ok {
			return c.JSON(200, fmt.Sprintf("key %d %d", c2.Limit, c2.Skip))
		}

		if c3, ok := cursor.(*couchdb.StartKeyCursor); ok {
			return c.JSON(200, fmt.Sprintf("key %d %s %s", c3.Limit, c3.NextKey, c3.NextDocID))
		}

		return fmt.Errorf("Wrong cursor type")
	})

	ts := httptest.NewServer(router)
	t.Cleanup(ts.Close)

	t.Run("ObjectMarshalling", func(t *testing.T) {
		foo := &Foo{FID: "courge", FRev: "1-abc", Bar: "baz"}
		raw, err := MarshalObject(foo)
		assert.NoError(t, err)
		var data map[string]interface{}
		err = json.Unmarshal(raw, &data)

		assert.NoError(t, err)
		assert.Equal(t, data["type"], "io.cozy.foos")
		assert.Equal(t, data["id"], "courge")
		assert.Contains(t, data, "meta")
		meta, _ := data["meta"].(map[string]interface{})
		assert.Equal(t, meta["rev"], "1-abc")
		assert.Contains(t, data, "attributes")
		attrs, _ := data["attributes"].(map[string]interface{})
		assert.Equal(t, attrs["bar"], "baz")
		assert.Contains(t, data, "links")
		links, _ := data["links"].(map[string]interface{})
		assert.Equal(t, links["self"], "/foos/courge")

		assert.Contains(t, data, "relationships")
		rels, _ := data["relationships"].(map[string]interface{})
		assert.Contains(t, rels, "single")
		single, _ := rels["single"].(map[string]interface{})
		assert.Contains(t, single, "links")
		links1, _ := single["links"].(map[string]interface{})
		assert.Equal(t, links1["related"], "/foos/courge/single")
		assert.Contains(t, single, "data")
		data1, _ := single["data"].(map[string]interface{})
		assert.Equal(t, data1["type"], "io.cozy.foos")
		assert.Equal(t, data1["id"], "qux")

		assert.Contains(t, rels, "multiple")
		multiple, _ := rels["multiple"].(map[string]interface{})
		assert.Contains(t, multiple, "links")
		links2, _ := multiple["links"].(map[string]interface{})
		assert.Equal(t, links2["related"], "/foos/courge/multiple")
		assert.Contains(t, multiple, "data")
		data2, _ := multiple["data"].([]interface{})
		assert.Len(t, data2, 1)
		qux, _ := data2[0].(map[string]interface{})
		assert.Equal(t, qux["type"], "io.cozy.foos")
		assert.Equal(t, qux["id"], "qux")
	})

	t.Run("Data", func(t *testing.T) {
		res, err := http.Get(ts.URL + "/foos/courge")
		assert.NoError(t, err)
		assert.Equal(t, "200 OK", res.Status, "should get a 200")
		assert.Equal(t, "application/vnd.api+json", res.Header.Get("Content-Type"))
		defer res.Body.Close()
		var body map[string]interface{}
		assert.NoError(t, json.NewDecoder(res.Body).Decode(&body))

		assert.Contains(t, body, "data")
		data := body["data"].(map[string]interface{})
		assert.Equal(t, data["type"], "io.cozy.foos")
		assert.Equal(t, data["id"], "courge")
		assert.Contains(t, data, "attributes")
		assert.Contains(t, data, "relationships")
		assert.Contains(t, data, "links")

		assert.Contains(t, body, "included")
		included := body["included"].([]interface{})
		assert.Len(t, included, 1)
		qux, _ := included[0].(map[string]interface{})
		assert.Equal(t, qux["type"], "io.cozy.foos")
		assert.Equal(t, qux["id"], "qux")
	})

	t.Run("Pagination", func(t *testing.T) {
		res, err := http.Get(ts.URL + "/paginated")
		assert.NoError(t, err)
		defer res.Body.Close()
		var c string
		assert.NoError(t, json.NewDecoder(res.Body).Decode(&c))
		assert.Equal(t, "key 13 %!s(<nil>) ", c)
	})

	t.Run("PaginationCustomLimit", func(t *testing.T) {
		res, err := http.Get(ts.URL + "/paginated?page[limit]=7")
		assert.NoError(t, err)
		defer res.Body.Close()
		var c string
		assert.NoError(t, json.NewDecoder(res.Body).Decode(&c))
		assert.Equal(t, "key 7 %!s(<nil>) ", c)
	})

	t.Run("PaginationBadNumber", func(t *testing.T) {
		res, err := http.Get(ts.URL + "/paginated?page[limit]=notnumber")
		assert.NoError(t, err)
		defer res.Body.Close()
		assert.NotEqual(t, http.StatusOK, res.StatusCode, "should give an error")
	})

	t.Run("PaginationWithCursor", func(t *testing.T) {
		res, err := http.Get(ts.URL + "/paginated?page[cursor]=%5B%5B%22a%22%2C%20%22b%22%5D%2C%20%22c%22%5D")
		assert.NoError(t, err)
		defer res.Body.Close()
		var c string
		assert.NoError(t, json.NewDecoder(res.Body).Decode(&c))
		assert.Equal(t, "key 13 [a b] c", c)
	})
}

type Foo struct {
	FID  string `json:"-"`
	FRev string `json:"-"`
	Bar  string `json:"bar"`
}

func (f *Foo) ID() string {
	return f.FID
}

func (f *Foo) Rev() string {
	return f.FRev
}

func (f *Foo) DocType() string {
	return "io.cozy.foos"
}

func (f *Foo) Clone() couchdb.Doc {
	return f
}

func (f *Foo) SetID(id string) {
	f.FID = id
}

func (f *Foo) SetRev(rev string) {
	f.FRev = rev
}

func (f *Foo) Links() *LinksList {
	return &LinksList{Self: "/foos/" + f.FID}
}

func (f *Foo) Relationships() RelationshipMap {
	qux := map[string]string{
		"type": "io.cozy.foos",
		"id":   "qux",
	}
	single := Relationship{
		Links: &LinksList{
			Related: "/foos/" + f.FID + "/single",
		},
		Data: qux,
	}
	multiple := Relationship{
		Links: &LinksList{
			Related: "/foos/" + f.FID + "/multiple",
		},
		Data: []map[string]string{qux},
	}
	return RelationshipMap{
		"single":   single,
		"multiple": multiple,
	}
}

func (f *Foo) Included() []Object {
	qux := &Foo{FID: "qux", FRev: "42-xyz", Bar: "quux"}
	return []Object{qux}
}

// Bare is a Foo that includes no other resource.
type Bare struct{ Foo }

func (b *Bare) Included() []Object { return nil }

func TestDataListWithIncluded(t *testing.T) {
	get := func(objs []Object) (*httptest.ResponseRecorder, map[string]interface{}) {
		rec := httptest.NewRecorder()
		c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
		links := &LinksList{Next: "/foos?page[skip]=2"}
		assert.NoError(t, DataListWithIncluded(c, http.StatusOK, objs, links))
		var body map[string]interface{}
		assert.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		return rec, body
	}
	ids := func(list interface{}) []interface{} {
		var ids []interface{}
		items, _ := list.([]interface{})
		for _, item := range items {
			ids = append(ids, item.(map[string]interface{})["id"])
		}
		return ids
	}

	rec, body := get([]Object{&Foo{FID: "courge"}, &Foo{FID: "potiron"}})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, ContentType, rec.Header().Get(echo.HeaderContentType))
	assert.Equal(t, []interface{}{"courge", "potiron"}, ids(body["data"]))
	assert.Equal(t, []interface{}{"qux", "qux"}, ids(body["included"]))
	assert.Equal(t, map[string]interface{}{"count": float64(2)}, body["meta"])
	assert.Equal(t, map[string]interface{}{"next": "/foos?page[skip]=2"}, body["links"])

	objs := []Object{&Bare{Foo{FID: "courge"}}, &Bare{Foo{FID: "potiron"}}}
	rec, body = get(objs)
	assert.Equal(t, []interface{}{"courge", "potiron"}, ids(body["data"]))
	assert.NotContains(t, body, "included")

	// Without included resources, the response is the one of DataList.
	list := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), list)
	assert.NoError(t, DataList(c, http.StatusOK, objs, &LinksList{Next: "/foos?page[skip]=2"}))
	assert.Equal(t, list.Body.String(), rec.Body.String())
	assert.Equal(t, list.Header(), rec.Header())
}

func TestExtractPaginationCursorRejectsNonPositiveLimit(t *testing.T) {
	for _, limit := range []string{"0", "-1", "-2147483648"} {
		req := httptest.NewRequest(http.MethodGet, "/?page[limit]="+limit, nil)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		cursor, err := ExtractPaginationCursor(c, 30, 100)
		assert.Nil(t, cursor, "page[limit]=%s", limit)
		var jerr *Error
		if assert.ErrorAs(t, err, &jerr, "page[limit]=%s", limit) {
			assert.Equal(t, http.StatusBadRequest, jerr.Status)
		}
	}
}
