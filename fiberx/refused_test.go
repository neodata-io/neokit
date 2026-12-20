package fiberx

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedBuffer collects log lines written from a server goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// fasthttp's error for a request it cannot parse quotes the raw request, which
// may hold another header's secret; that text is neither an answer nor a log line.
func TestARequestTheServerRefusesIsNotEchoedBack(t *testing.T) {
	var logged lockedBuffer
	app := fiber.New(fiber.Config{ErrorHandler: (&Errors{Log: slog.New(slog.NewJSONHandler(&logged, nil))}).Render})
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.ShutdownWithTimeout(time.Second) })

	conn, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer hunter2\r\nno colon here\r\n\r\n")
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.JSONEq(t, `{"error":"Bad Request","code":"bad_request"}`, string(raw))
	require.Eventually(t, func() bool { return strings.Contains(logged.String(), "request refused") }, time.Second, 10*time.Millisecond)
	assert.NotContains(t, logged.String(), "hunter2")
}

// A handler's own fiber.Error is a deliberate public sentence and stays one.
func TestAHandlersOwnFiberErrorKeepsItsMessage(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: NewErrors(nil).Render})
	app.Get("/", func(fiber.Ctx) error { return fiber.NewError(fiber.StatusBadRequest, "pick a date in the future") })
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	assert.JSONEq(t, `{"error":"pick a date in the future","code":"bad_request"}`, string(raw))
}

func TestCodeForStatusNamesTheStatusesFiberAnswersItself(t *testing.T) {
	for status, want := range map[int]string{
		fiber.StatusMethodNotAllowed:            "method_not_allowed",
		fiber.StatusRequestTimeout:              "request_timeout",
		fiber.StatusRequestEntityTooLarge:       "content_too_large",
		fiber.StatusRequestHeaderFieldsTooLarge: "headers_too_large",
	} {
		assert.Equal(t, want, CodeForStatus(status), "status %d", status)
	}
}
