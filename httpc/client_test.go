package httpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestDoJSON_SuccessSendsAndDecodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", r.Header.Get("Content-Type"))
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["ping"] != "pong" {
			t.Errorf("request body = %v, want ping=pong", in)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "yes"})
	}))
	defer srv.Close()

	bc := NewBaseClient(srv.URL, "test", nil)
	var out map[string]string
	if err := bc.DoJSON(t.Context(), http.MethodPost, bc.URL("/x"), map[string]string{"ping": "pong"}, &out); err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	if out["ok"] != "yes" {
		t.Errorf("decoded = %v, want ok=yes", out)
	}
}

func TestDoJSON_Non2xxReturnsAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	bc := NewBaseClient(srv.URL, "svc", nil)
	err := bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, nil)

	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not *APIError", err)
	}
	if apiErr.StatusCode != http.StatusInternalServerError {
		t.Errorf("StatusCode = %d, want 500", apiErr.StatusCode)
	}
	if apiErr.Body != "boom" {
		t.Errorf("Body = %q, want boom", apiErr.Body)
	}
	// The reply stays on the error for code to read, but out of the message,
	// which is what reaches a log: an upstream reply can carry a credential.
	if want := "svc API 500"; apiErr.Error() != want {
		t.Errorf("Error() = %q, want %q", apiErr.Error(), want)
	}
}

func TestDoJSON_NoRetryWithoutTokenSource(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	bc := NewBaseClient(srv.URL, "test", nil)
	if err := bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, nil); err == nil {
		t.Fatal("expected an error on 401")
	}
	if calls != 1 {
		t.Errorf("server calls = %d, want 1 (no retry without TokenSource)", calls)
	}
}

func TestDoJSON_RefreshesAndRetriesOnce_On401(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusUnauthorized) // reject the first (cached) token
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token-2" {
			t.Errorf("retry Authorization = %q, want Bearer token-2 (forced refresh)", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "yes"})
	}))
	defer srv.Close()

	var logins int32
	bc := NewBaseClient(srv.URL, "test", nil)
	bc.Tokens = NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("token-%d", atomic.AddInt32(&logins, 1)), time.Hour, nil
	})

	var out map[string]string
	if err := bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, &out); err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	if calls != 2 {
		t.Errorf("server calls = %d, want 2 (one retry)", calls)
	}
	if logins != 2 {
		t.Errorf("logins = %d, want 2 (initial + forced refresh)", logins)
	}
	if out["ok"] != "yes" {
		t.Errorf("decoded = %v, want ok=yes", out)
	}
}

// bearerGet is the request/decode half a caller supplies to [DoWithTokenRetry],
// written out here so these tests pin its contract: refresh exactly once on a
// 401, and pass any other status straight back untouched.
func bearerGet(ctx context.Context, hc *http.Client, ts TokenSource, url string) (int, []byte, error) {
	return DoWithTokenRetry(ctx, ts, func(token string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := hc.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer drainClose(resp.Body)
		body, err := ReadAllLimited(resp.Body, 0)
		return resp.StatusCode, body, err
	})
}

func TestDoWithTokenRetry_RetriesOn401(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Header.Get("Authorization") != "Bearer token-2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	var logins int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("token-%d", atomic.AddInt32(&logins, 1)), time.Hour, nil
	})

	status, body, err := bearerGet(t.Context(), srv.Client(), ts, srv.URL)
	if err != nil {
		t.Fatalf("bearerGet: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("status = %d, want 200 after the 401 refresh", status)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("body = %q, want the payload after refresh", body)
	}
	if logins != 2 {
		t.Errorf("logins = %d, want 2 (initial + forced refresh)", logins)
	}
	if calls != 2 {
		t.Errorf("server calls = %d, want 2 (401 then 200)", calls)
	}
}

// A 204 ("nothing playing") is not a 401, so the status passes straight back
// without a retry or a second login.
func TestDoWithTokenRetry_PassesThrough204(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	var logins int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("token-%d", atomic.AddInt32(&logins, 1)), time.Hour, nil
	})

	status, _, err := bearerGet(t.Context(), srv.Client(), ts, srv.URL)
	if err != nil {
		t.Fatalf("bearerGet: %v", err)
	}
	if status != http.StatusNoContent {
		t.Errorf("status = %d, want 204 passthrough", status)
	}
	if calls != 1 || logins != 1 {
		t.Errorf("calls=%d logins=%d, want 1/1 (no retry on a non-401)", calls, logins)
	}
}

// TestBaseClient_DebugRingOneEntryPerCall pins the shared send() core: both the
// JSON path (DoJSON) and the raw-bytes path (Bytes) must record exactly one debug
// entry per request — on success and on a non-2xx alike — so the extraction can't
// double-push or drop the outbound-request trace the admin UI relies on.
func TestBaseClient_DebugRingOneEntryPerCall(t *testing.T) {
	t.Run("DoJSON success and non-2xx", func(t *testing.T) {
		var code int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()

		bc := NewBaseClient(srv.URL, "svc", nil)
		bc.Debug = NewDebugRing(10)

		code = http.StatusOK
		_ = bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, nil)
		if n := len(bc.Debug.Entries()); n != 1 {
			t.Fatalf("after one 200 DoJSON, debug entries = %d, want 1", n)
		}
		code = http.StatusInternalServerError
		_ = bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, nil)
		if n := len(bc.Debug.Entries()); n != 2 {
			t.Fatalf("after a second (500) DoJSON, debug entries = %d, want 2", n)
		}
	})

	t.Run("Bytes success and non-2xx", func(t *testing.T) {
		var code int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write(pngBytes)
		}))
		defer srv.Close()

		bc := NewBaseClient(srv.URL, "svc", nil)
		bc.Debug = NewDebugRing(10)

		code = http.StatusOK
		_, _, _ = bc.Bytes(t.Context(), http.MethodGet, bc.URL("/art"), 0)
		if n := len(bc.Debug.Entries()); n != 1 {
			t.Fatalf("after one 200 Bytes, debug entries = %d, want 1", n)
		}
		code = http.StatusNotFound
		_, _, _ = bc.Bytes(t.Context(), http.MethodGet, bc.URL("/art"), 0)
		if n := len(bc.Debug.Entries()); n != 2 {
			t.Fatalf("after a second (404) Bytes, debug entries = %d, want 2", n)
		}
	})
}

func TestDoJSON_MarshalError(t *testing.T) {
	bc := NewBaseClient("http://example.invalid", "test", nil)
	err := bc.DoJSON(t.Context(), http.MethodPost, bc.URL("/x"), make(chan int), nil)
	if err == nil {
		t.Fatal("expected a marshal error")
	}
}

func TestDoJSON_DecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{not json"))
	}))
	defer srv.Close()

	bc := NewBaseClient(srv.URL, "test", nil)
	var out map[string]string
	if err := bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, &out); err == nil {
		t.Fatal("expected a decode error")
	}
}

func TestAuthFuncs(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://example.invalid", nil)

	HeaderAuth("X-Api-Key", "k")(req)
	if got := req.Header.Get("X-Api-Key"); got != "k" {
		t.Errorf("HeaderAuth set %q, want k", got)
	}
	BearerAuth("tok")(req)
	if got := req.Header.Get("Authorization"); got != "Bearer tok" {
		t.Errorf("BearerAuth set %q, want Bearer tok", got)
	}
	BasicAuth("u", "p")(req)
	if u, p, ok := req.BasicAuth(); !ok || u != "u" || p != "p" {
		t.Errorf("BasicAuth = %q/%q ok=%v, want u/p true", u, p, ok)
	}
}

func TestURL(t *testing.T) {
	bc := NewBaseClient("http://host:8080/", "test", nil) // trailing slash trimmed
	if got := bc.URL("/api/x"); got != "http://host:8080/api/x" {
		t.Errorf("URL = %q", got)
	}
	if got := bc.URL("/api/%s/%d", "u", 7); got != "http://host:8080/api/u/7" {
		t.Errorf("URL with args = %q", got)
	}
}

func TestCachingTokenSource_CachesUntilForced(t *testing.T) {
	var logins int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("t%d", atomic.AddInt32(&logins, 1)), time.Hour, nil
	})
	ctx := t.Context()

	for i := range 3 {
		if tok, _ := ts.Token(ctx, ""); tok != "t1" {
			t.Fatalf("call %d token = %q, want t1 (cached)", i, tok)
		}
	}
	if logins != 1 {
		t.Fatalf("logins = %d, want 1", logins)
	}

	// Passing the stale token (still the cached "t1") forces a refresh.
	if tok, _ := ts.Token(ctx, "t1"); tok != "t2" {
		t.Fatalf("forced token = %q, want t2", tok)
	}
	if logins != 2 {
		t.Errorf("logins after force = %d, want 2", logins)
	}
}

func TestCachingTokenSource_RefreshesAfterExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logins atomic.Int32
		ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
			return fmt.Sprintf("t%d", logins.Add(1)), 20 * time.Millisecond, nil
		})
		ctx := t.Context()

		if tok, _ := ts.Token(ctx, ""); tok != "t1" {
			t.Fatalf("first token = %q, want t1", tok)
		}
		// ttl (20ms) ≤ margin, so expiry is now+ttl.
		time.Sleep(21 * time.Millisecond)
		if tok, _ := ts.Token(ctx, ""); tok != "t2" {
			t.Fatalf("post-expiry token = %q, want t2", tok)
		}
	})
}

func TestCachingTokenSource_UnknownTTLReusesUntilForced(t *testing.T) {
	var logins int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("t%d", atomic.AddInt32(&logins, 1)), 0, nil // ttl<=0 → unknown lifetime
	})
	ctx := t.Context()

	ts.Token(ctx, "")
	ts.Token(ctx, "")
	if logins != 1 {
		t.Errorf("logins = %d, want 1 (unknown ttl reused)", logins)
	}
	// Passing the stale token (still the cached "t1") forces a refresh.
	if _, _ = ts.Token(ctx, "t1"); logins != 2 {
		t.Errorf("logins after force = %d, want 2", logins)
	}
}

func TestCachingTokenSource_PropagatesLoginError(t *testing.T) {
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return "", 0, errors.New("login failed")
	})
	if _, err := ts.Token(t.Context(), ""); err == nil {
		t.Fatal("expected the login error to propagate")
	}
}

// TestCachingTokenSource_DedupesConcurrentForcedRefresh verifies the stampede
// guard: when several in-flight requests all get a 401 and force-refresh with the
// same stale token, only one re-login happens — the rest see the already-refreshed
// token and reuse it, rather than each hammering a rate-limited auth endpoint.
func TestCachingTokenSource_DedupesConcurrentForcedRefresh(t *testing.T) {
	var logins int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		return fmt.Sprintf("t%d", atomic.AddInt32(&logins, 1)), time.Hour, nil
	})
	ctx := t.Context()

	stale, _ := ts.Token(ctx, "") // everyone observed "t1", then all get a 401
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, _ = ts.Token(ctx, stale)
		})
	}
	wg.Wait()

	if logins != 2 {
		t.Errorf("logins = %d, want 2 (initial + exactly one deduped refresh)", logins)
	}
}

// The DebugRing copy of a failed request was redacted and the error handed to
// the caller was not — and the error is the one that reaches the log.
func TestATransportErrorDoesNotLeakTheQueryCredential(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := dead.URL
	dead.Close()

	bc := NewBaseClient(base, "svc", nil)
	bc.HTTPClient = NewHTTPClient(HTTPOptions{Retry: &RetryConfig{}})

	errs := map[string]error{
		"DoJSON":           bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x?api_key=S3CRET"), nil, nil),
		"DoJSON malformed": bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/%zz?api_key=S3CRET"), nil, nil),
	}
	_, _, errs["Bytes"] = bc.Bytes(t.Context(), http.MethodGet, bc.URL("/x?api_key=S3CRET"), 0)
	_, _, errs["Bytes malformed"] = bc.Bytes(t.Context(), http.MethodGet, bc.URL("/%zz?api_key=S3CRET"), 0)

	for name, err := range errs {
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		if strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%s: the error leaked the query credential: %v", name, err)
		}
	}
	// Redacting must not cost the classification.
	if got := Classify(errs["DoJSON"]); got != FaultUnavailable {
		t.Errorf("Classify = %q, want %q", got, FaultUnavailable)
	}
}

// A DELETE answered 204, or a 200 with nothing in it, has succeeded. Reporting
// "decode failed: EOF" made every caller special-case its own happy path.
func TestDoJSON_AnEmptyBodyIsSuccess(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusOK} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		bc := NewBaseClient(srv.URL, "test", nil)
		out := map[string]string{"untouched": "yes"}
		err := bc.DoJSON(t.Context(), http.MethodDelete, bc.URL("/x"), nil, &out)
		srv.Close()
		if err != nil {
			t.Errorf("status %d: err = %v, want success", status, err)
		}
		if out["untouched"] != "yes" {
			t.Errorf("status %d: out was modified: %v", status, out)
		}
	}
}

// A body cut off mid-document is still a failure, not an empty success.
func TestDoJSON_ATruncatedBodyIsStillADecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"a":`))
	}))
	defer srv.Close()

	bc := NewBaseClient(srv.URL, "test", nil)
	var out map[string]string
	if err := bc.DoJSON(t.Context(), http.MethodGet, bc.URL("/x"), nil, &out); err == nil {
		t.Fatal("expected a decode error")
	}
}

// A caller waiting on someone else's login stops at its own deadline.
func TestCachingTokenSource_AWaiterGivesUpWithItsOwnContext(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		<-gate
		return "tok", time.Hour, nil
	})
	go func() { _, _ = ts.Token(context.Background(), "") }()
	time.Sleep(50 * time.Millisecond) // the first caller is now logging in

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	got := make(chan error, 1)
	go func() { _, err := ts.Token(ctx, ""); got <- err }()
	select {
	case err := <-got:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the caller's own deadline", err)
		}
	case <-time.After(time.Second):
		t.Error("waited past its deadline behind another caller's login")
	}
}

// Callers already waiting share a failed login instead of each running their own
// against an auth endpoint that is down.
func TestCachingTokenSource_WaitersShareAFailedLogin(t *testing.T) {
	gate := make(chan struct{})
	var logins atomic.Int32
	ts := NewCachingTokenSource(func(context.Context) (string, time.Duration, error) {
		logins.Add(1)
		<-gate
		return "", 0, errors.New("auth endpoint down")
	})
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := ts.Token(t.Context(), ""); err == nil {
				t.Error("Token succeeded against a failing login")
			}
		})
	}
	time.Sleep(100 * time.Millisecond) // let all five queue on the one login
	close(gate)
	wg.Wait()
	if n := logins.Load(); n != 1 {
		t.Errorf("login ran %d times, want 1", n)
	}
}
