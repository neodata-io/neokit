package fiberx

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type namedItem struct {
	Name string `json:"name" validate:"required"`
}

// bindStatus posts body to a handler that binds it into target and answers with
// the status BindAndValidate's error renders as, or 204.
func bindStatus(t *testing.T, body string, target func() any) int {
	t.Helper()
	app := fiber.New()
	app.Post("/", func(c fiber.Ctx) error {
		if err := BindAndValidate(c, NewValidator(), target()); err != nil {
			return NewErrors(nil).WriteError(c, err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})
	req := httptest.NewRequest(fiber.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	require.NoError(t, err)
	return resp.StatusCode
}

func TestBindAndValidateAcceptsAJSONArray(t *testing.T) {
	got := bindStatus(t, `[{"name":"a"},{"name":"b"}]`, func() any { return &[]namedItem{} })
	assert.Equal(t, fiber.StatusNoContent, got)
}

func TestBindAndValidateChecksEachElementOfAnArray(t *testing.T) {
	got := bindStatus(t, `[{"name":"a"},{}]`, func() any { return &[]namedItem{} })
	assert.Equal(t, fiber.StatusBadRequest, got)
}

// A body with no struct to carry tags has nothing to validate; it used to
// answer 400 with the validator's own complaint, naming a Go type.
func TestBindAndValidateAcceptsAMapBody(t *testing.T) {
	got := bindStatus(t, `{"any":"thing"}`, func() any { return &map[string]any{} })
	assert.Equal(t, fiber.StatusNoContent, got)
}

type guardedItem struct {
	Name    string `json:"name" validate:"required"`
	IsAdmin bool   `json:"-"`
}

// Form, multipart and XML decoders ignore json tags and match Go field names, so
// a body in any of them could set a field the JSON shape hides.
func TestBindAndValidateDecodesJSONOnly(t *testing.T) {
	for _, tc := range []struct {
		ctype, body string
		want        int
	}{
		{"application/json", `{"name":"a","IsAdmin":true}`, fiber.StatusNoContent},
		{"application/json; charset=utf-8", `{"name":"a"}`, fiber.StatusNoContent},
		{"Application/JSON", `{"name":"a"}`, fiber.StatusNoContent},
		{"application/x-www-form-urlencoded", "name=a&IsAdmin=true", fiber.StatusUnsupportedMediaType},
		{"multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"IsAdmin\"\r\n\r\ntrue\r\n--x--\r\n", fiber.StatusUnsupportedMediaType},
		{"application/xml", "<x><Name>a</Name><IsAdmin>true</IsAdmin></x>", fiber.StatusUnsupportedMediaType},
		{"text/xml", "<x><Name>a</Name><IsAdmin>true</IsAdmin></x>", fiber.StatusUnsupportedMediaType},
		{"", `{"name":"a"}`, fiber.StatusUnsupportedMediaType},
	} {
		var item guardedItem
		app := fiber.New()
		app.Post("/", func(c fiber.Ctx) error {
			if err := BindAndValidate(c, NewValidator(), &item); err != nil {
				return NewErrors(nil).WriteError(c, err)
			}
			return c.SendStatus(fiber.StatusNoContent)
		})
		req := httptest.NewRequest(fiber.MethodPost, "/", strings.NewReader(tc.body))
		if tc.ctype != "" {
			req.Header.Set("Content-Type", tc.ctype)
		}
		resp, err := app.Test(req)
		require.NoError(t, err)
		assert.Equal(t, tc.want, resp.StatusCode, tc.ctype)
		assert.False(t, item.IsAdmin, "%s set a field its json tag hides", tc.ctype)
	}
}
