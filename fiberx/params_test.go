package fiberx_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/fiberx"
)

func pathParam(t *testing.T, rawPath string) string {
	t.Helper()
	web := fiber.New()
	web.Get("/items/:id", func(c fiber.Ctx) error { return c.SendString(fiberx.PathParam(c, "id")) })
	req := httptest.NewRequest("GET", "http://x/", nil)
	req.URL.Opaque = rawPath // as a client sends it, unparsed
	resp, err := web.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestPathParamDecodesAnEscapedID(t *testing.T) {
	if got := pathParam(t, "/items/app%3Anetflix"); got != "app:netflix" {
		t.Fatalf("got %q", got)
	}
}

// Fail closed: an id that does not decode is no id, not the raw bytes, which
// a handler forwarding ids to a vendor would pass on unchecked.
func TestPathParamRefusesAMalformedEscape(t *testing.T) {
	for _, raw := range []string{"/items/light.%zz", "/items/a%", "/items/%2"} {
		if got := pathParam(t, raw); got != "" {
			t.Errorf("%s: got %q, want no id", raw, got)
		}
	}
}
