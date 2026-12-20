package fiberx

import (
	"net/url"

	"github.com/gofiber/fiber/v3"
)

// PathParam returns a route parameter with its percent-escapes decoded.
//
// Fiber routes on the *original* (escaped) path unless the app sets
// UnescapePath, which we deliberately leave off: turning it on would also decode
// %2F into a path separator and so change how every route matches. The cost is
// that c.Params returns the raw, still-escaped segment — so an id that carries a
// reserved character never reaches the handler intact. A browser sending
// encodeURIComponent("app:netflix") produces "app%3Anetflix", and a handler
// comparing it against its own "app:netflix" would never match.
//
// Use this for any parameter whose value is an opaque id rather than something
// the route shape guarantees. A value with no escapes is returned unchanged. A
// malformed escape returns "", no id, so it fails closed even in a handler that
// passes ids on unchecked.
//
// The decoded value may contain "/", ".." or NUL ("..%2F..%2Fetc" is
// "../../etc"): check it before it names a file, a path or a URL.
func PathParam(c fiber.Ctx, key string) string {
	return decodeParam(c.Params(key))
}

func decodeParam(raw string) string {
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return ""
	}
	return decoded
}
