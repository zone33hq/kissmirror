package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// authFixture resolves a configuration whose first upstream holds a
// basic-auth secret read from the environment.
func authFixture(t *testing.T) *Config {
	t.Helper()
	cfg, err := loadString(t, companyFile, map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAuthNeverPrintsItsSecret(t *testing.T) {
	cfg := authFixture(t)
	up := cfg.Repo("pypi").Upstreams[0]
	a := up.Auth
	printed := []string{
		fmt.Sprintf("%v", a), fmt.Sprintf("%+v", a), fmt.Sprintf("%#v", a), fmt.Sprintf("%s", a), //nolint:staticcheck // what %s prints is the test
		fmt.Sprintf("%v", *a), fmt.Sprintf("%+v", *a), fmt.Sprintf("%#v", *a), fmt.Sprintf("%s", *a), //nolint:staticcheck // what %s prints is the test
		fmt.Sprintf("%v", up), fmt.Sprintf("%+v", *up), fmt.Sprintf("%#v", *up),
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", *cfg),
	}
	for _, s := range printed {
		if strings.Contains(s, "s3cret") {
			t.Errorf("a secret was printed: %s", s)
		}
	}
	// Where the credential comes from must stay visible.
	for _, s := range []string{fmt.Sprintf("%v", a), fmt.Sprintf("%#v", *a)} {
		if !strings.Contains(s, "ci") || !strings.Contains(s, "NEXUS_PASSWORD") {
			t.Errorf("%q does not say where the credential comes from", s)
		}
	}
	// Token auth names its variable too, and an empty Auth says so.
	if got := fmt.Sprintf("%v", Auth{TokenEnv: "TOKEN_VAR", token: "t-1"}); !strings.Contains(got, "TOKEN_VAR") || strings.Contains(got, "t-1") {
		t.Errorf("token auth: %q", got)
	}
	if got := fmt.Sprintf("%v", Auth{}); got == "" {
		t.Error("an empty Auth must still print something")
	}
}

func TestAuthNeverLogsItsSecret(t *testing.T) {
	a := authFixture(t).Repo("pypi").Upstreams[0].Auth
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	}
	for name, newHandler := range handlers {
		var b bytes.Buffer
		slog.New(newHandler(&b)).Info("upstream", "auth", a, "value", *a)
		out := b.String()
		if strings.Contains(out, "s3cret") {
			t.Errorf("the %s handler logged the secret: %s", name, out)
		}
		if !strings.Contains(out, "NEXUS_PASSWORD") {
			t.Errorf("the %s handler lost the variable name: %s", name, out)
		}
	}
}
