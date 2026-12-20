package fiberx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ifMatch(t *testing.T, header string, current int) (version int, conditional bool, checked error) {
	t.Helper()
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		version, conditional = IfMatchVersion(c)
		checked = CheckIfMatch(c, current)
		return nil
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(fiber.HeaderIfMatch, header)
	_, err := app.Test(req)
	require.NoError(t, err)
	return version, conditional, checked
}

// The two helpers read a list the same way, so a store that writes on
// IfMatchVersion and a handler that checks with CheckIfMatch never disagree.
func TestBothIfMatchHelpersReadAListAlike(t *testing.T) {
	for _, tc := range []struct {
		header  string
		version int
		pass    bool
	}{
		{`"3"`, 3, true},
		{`W/"3", "3"`, 3, true},
		{`"2", "3"`, -1, false},
		{`"3", "x"`, -1, false},
		{`"2", *`, 0, true},
	} {
		version, conditional, checked := ifMatch(t, tc.header, 3)
		if tc.version == 0 {
			assert.False(t, conditional, tc.header)
		} else {
			assert.Equal(t, tc.version, version, tc.header)
		}
		assert.Equal(t, tc.pass, checked == nil, "CheckIfMatch with %s", tc.header)
	}
}

// If-None-Match compares weakly (RFC 9110 §13.1.2), so the version tags this
// package issues can produce a 304.
func TestIfNoneMatchComparesWeakly(t *testing.T) {
	assert.True(t, ETagMatches(`W/"3"`, ETagForVersion(3)))
	assert.True(t, ETagMatches(`"3"`, ETagForVersion(3)))
	assert.True(t, ETagMatches(`W/"3"`, `"3"`))
	assert.False(t, ETagMatches(`W/"4"`, ETagForVersion(3)))
}
