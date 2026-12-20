package config_test

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodata-io/neokit/config"
)

// An application embeds Base and adds its own fields, so there is one struct and
// one parse. If embedding did not work, every project would need two calls and
// two error paths.
type appConfig struct {
	config.Base
	Issuer string `env:"TEST_ISSUER"`
}

func TestLoadAppliesDefaults(t *testing.T) {
	got, err := config.Load[appConfig]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Port != 8080 {
		t.Errorf("Port = %d, want the 8080 default", got.Port)
	}
	if got.LogLevel != "info" || got.LogFormat != "auto" {
		t.Errorf("log defaults not applied: %+v", got.Base)
	}
	// Fail closed: no origin is trusted cross-site until a deployment names one.
	if len(got.CorsOrigins) != 0 {
		t.Errorf("CorsOrigins = %v, want none by default", got.CorsOrigins)
	}
}

func TestLoadReadsTheEnvironmentIncludingEmbeddedFields(t *testing.T) {
	t.Setenv("PORT", "9999")
	t.Setenv("TEST_ISSUER", "https://id.example.com")
	t.Setenv("CORS_ORIGINS", "https://a.test,https://b.test")
	t.Setenv("BIND_ADDR", "127.0.0.1")

	got, err := config.Load[appConfig]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Port != 9999 {
		t.Errorf("Port = %d, want the environment's 9999", got.Port)
	}
	if got.Issuer != "https://id.example.com" {
		t.Errorf("Issuer = %q — the caller's own fields must parse too", got.Issuer)
	}
	if len(got.CorsOrigins) != 2 {
		t.Errorf("CorsOrigins = %v, want two entries split on the comma", got.CorsOrigins)
	}
	if got.BindAddr != "127.0.0.1" {
		t.Errorf("BindAddr = %q, want the environment's loopback", got.BindAddr)
	}
}

// A malformed value must say which setting and what it choked on. "invalid
// syntax" with neither is the error that costs an hour.
func TestLoadNamesTheOffendingField(t *testing.T) {
	t.Setenv("PORT", "not-a-number")

	_, err := config.Load[appConfig]()
	if err == nil {
		t.Fatal("want an error for an unparseable PORT")
	}
	if !strings.Contains(err.Error(), "Port") {
		t.Errorf("err = %v, want it to name the Port field", err)
	}
}

// A value that does not parse may be a secret in the wrong field or a URL with
// credentials, and the boot error goes to the log; it names the field only.
func TestLoadNeverQuotesAValueItCouldNotParse(t *testing.T) {
	t.Setenv("PORT", "hunter2-not-a-port")
	t.Setenv("NEOKIT_URL_TEST", "https://svc:hunter2@upstream.internal:80a/path")

	_, err := config.Load[urlConfig]()
	if err == nil {
		t.Fatal("want an error for an unparseable PORT and URL")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err quotes the value: %v", err)
	}
	for _, field := range []string{"Port", "Upstream"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("err = %v, want it to name %s", err, field)
		}
	}
}

type urlConfig struct {
	config.Base
	Upstream url.URL `env:"NEOKIT_URL_TEST"`
}

// godotenv's parse error quotes the file from the bad line to its end, which
// is every secret after a typo.
func TestLoadNeverQuotesAMalformedDotenv(t *testing.T) {
	dir := writeDotenv(t, "this line has no equals sign\nMETRICS_TOKEN=hunter2-token\n")
	_, err := config.Load[dotenvConfig](filepath.Join(dir, ".env"))
	if err == nil {
		t.Fatal("want an error for a malformed dotenv")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err quotes the file: %v", err)
	}
	if !strings.Contains(err.Error(), ".env") {
		t.Errorf("err = %v, want it to name the file", err)
	}
}

type dotenvConfig struct {
	Value string `env:"NEOKIT_DOTENV_TEST"`
}

func writeDotenv(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Unsetenv("NEOKIT_DOTENV_TEST") })
	return dir
}

func TestLoadIgnoresDotenvUnlessNamed(t *testing.T) {
	t.Chdir(writeDotenv(t, "NEOKIT_DOTENV_TEST=from-file\n"))

	got, err := config.Load[dotenvConfig]()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Value != "" {
		t.Errorf("Value = %q — a .env nobody named must not be read", got.Value)
	}
}

func TestLoadFillsGapsFromANamedDotenv(t *testing.T) {
	dir := writeDotenv(t, "NEOKIT_DOTENV_TEST=from-file\n")

	got, err := config.Load[dotenvConfig](filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Value != "from-file" {
		t.Errorf("Value = %q, want the file's value", got.Value)
	}
}

func TestLoadPrefersTheEnvironmentOverTheDotenv(t *testing.T) {
	dir := writeDotenv(t, "NEOKIT_DOTENV_TEST=from-file\n")
	t.Setenv("NEOKIT_DOTENV_TEST", "from-env")

	got, err := config.Load[dotenvConfig](filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Value != "from-env" {
		t.Errorf("Value = %q, want the environment to win", got.Value)
	}
}

// A container has no .env, so naming one must not fail there.
func TestLoadSkipsAMissingDotenv(t *testing.T) {
	if _, err := config.Load[dotenvConfig](filepath.Join(t.TempDir(), ".env")); err != nil {
		t.Fatalf("Load: %v", err)
	}
}
