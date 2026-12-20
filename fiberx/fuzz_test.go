package fiberx

import (
	"net/url"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

// A malformed If-Match must never be read as a real version: it either means
// "no precondition" or a version that cannot match (-1).
func FuzzIfMatchVersion(f *testing.F) {
	for _, seed := range []string{"", "*", `W/"3"`, `"3"`, `"3", "4"`, `W/"x"`, `"`, ",", `W/`} {
		f.Add(seed)
	}
	app := fiber.New()
	f.Fuzz(func(t *testing.T, header string) {
		c := app.AcquireCtx(&fasthttp.RequestCtx{})
		defer app.ReleaseCtx(c)
		c.Request().Header.Set(fiber.HeaderIfMatch, header)
		// What the handler will actually see: fasthttp normalises header values.
		seen := c.Get(fiber.HeaderIfMatch)

		version, conditional := IfMatchVersion(c)
		if !conditional && version != 0 {
			t.Fatalf("IfMatchVersion(%q) = (%d, false), want version 0 when unconditional", seen, version)
		}
		// The two helpers agree on every version: a store writing on one and a
		// handler checking with the other never disagree.
		for _, current := range []int{0, 1, 3, max(version, 0), version + 1} {
			want := !conditional || version == current
			if got := CheckIfMatch(c, current) == nil; got != want {
				t.Fatalf("If-Match %q at version %s: CheckIfMatch passes = %v, IfMatchVersion = (%d, %v)",
					seen, strconv.Itoa(current), got, version, conditional)
			}
		}
	})
}

// ETagMatches must not panic on any header, and a tag always matches itself.
func FuzzETagMatches(f *testing.F) {
	f.Add(`"abc"`, `"abc"`)
	f.Add(`W/"abc", "def"`, `"def"`)
	f.Add("*", `"x"`)
	f.Add(",,,", "")
	f.Fuzz(func(t *testing.T, header, etag string) {
		_ = ETagMatches(header, etag)
		if tag := ETagForBytes([]byte(etag)); !ETagMatches(tag, tag) {
			t.Fatalf("ETagMatches(%q, %q) = false", tag, tag)
		}
	})
}

// A path segment is either decoded exactly or refused: never handed back raw.
func FuzzPathParam(f *testing.F) {
	for _, seed := range []string{"", "a", "app%3Anetflix", "%zz", "a%", "%2F", "%%"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := decodeParam(raw)
		want, err := url.PathUnescape(raw)
		if err != nil {
			want = ""
		}
		if got != want {
			t.Fatalf("decodeParam(%q) = %q, want %q", raw, got, want)
		}
	})
}
