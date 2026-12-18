package couchdb

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsRequestNotSent(t *testing.T) {
	cause := errors.New("request failed")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"request construction", newRequestError(cause), true},
		{"ID validation", newBadIDError(""), true},
		{"unknown transport phase", newConnectionError(cause), false},
		{"response read", newIOReadError(cause), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsRequestNotSent(fmt.Errorf("wrapped: %w", tc.err)))
		})
	}
}

func TestError_JSON(t *testing.T) {
	couchError := Error{
		StatusCode: 200,
		CouchdbJSON: []byte(`{
			"hello": "couchdb"
		}`),
		Name:     "a name",
		Reason:   "a reason",
		Original: fmt.Errorf("universe %d", 42),
	}

	asJSON := couchError.JSON()

	expectedMap := map[string]interface{}{
		"ok":       false,
		"status":   "200",
		"error":    "a name",
		"reason":   "a reason",
		"original": "universe 42",
	}

	assert.EqualValues(t, expectedMap, asJSON)
}
