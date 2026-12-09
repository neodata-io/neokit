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
