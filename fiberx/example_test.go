package fiberx_test

import (
	"fmt"
	"io"
	"net/http/httptest"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/errs"
	"github.com/neodata-io/neokit/fiberx"
)

// A handler returns an error; it never writes the error body itself. The
// wrapped cause is logged, and only the public envelope reaches the client.
func ExampleErrors() {
	envelope := fiberx.NewErrors(nil) // app.New installs one as a.Errors
	web := fiber.New(fiber.Config{ErrorHandler: envelope.Render})

	web.Get("/tasks/:id", func(c fiber.Ctx) error {
		return fmt.Errorf("task %s: %w", fiberx.PathParam(c, "id"), errs.ErrNotFound)
	})

	resp, err := web.Test(httptest.NewRequest("GET", "/tasks/42", nil))
	if err != nil {
		panic(err)
	}
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(resp.StatusCode, string(body))
	// Output: 404 {"code":"not_found","error":"not found"}
}
