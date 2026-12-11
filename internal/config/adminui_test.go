package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The admin UI is off unless a password is configured (step-3 spec §4), and
// the idle limit of a session defaults to twelve hours.
func TestAdminUIIsOffByDefault(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.AdminUI
	if a.Enabled() || a.Password() != "" || a.PasswordFile != "" || a.PasswordEnv != "" {
		t.Fatalf("admin_ui: %v, enabled %v", a, a.Enabled())
	}
	if a.SessionHours != 12 {
		t.Errorf("session_hours = %d, want the default 12", a.SessionHours)
	}
	// session_hours alone, with neither form of the password, is a valid
	// file whose UI stays off: the operator may prepare the block before the
	// secret exists.
	cfg, err = loadString(t, "data: /d\nadmin_ui: { session_hours: 4 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUI.Enabled() || cfg.AdminUI.SessionHours != 4 {
		t.Fatalf("admin_ui: %v, enabled %v", cfg.AdminUI, cfg.AdminUI.Enabled())
	}
}

// The secret is read like an upstream's auth: the whole file with its
// trailing newline stripped, or the variable as it is (spec §4).
func TestAdminUIPassword(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte("  a pass phrase \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadString(t, "data: /d\nadmin_ui: { password_file: "+pw+", session_hours: 8 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.AdminUI
	if !a.Enabled() || a.Password() != "  a pass phrase " || a.PasswordFile != pw || a.SessionHours != 8 {
		t.Fatalf("from a file: %v, password %q", a, a.Password())
	}

	cfg, err = loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD }\n", map[string]string{"ADMIN_PASSWORD": "from-env"})
	if err != nil {
		t.Fatal(err)
	}
	a = cfg.AdminUI
	if !a.Enabled() || a.Password() != "from-env" || a.PasswordEnv != "ADMIN_PASSWORD" {
		t.Fatalf("from the environment: %v, password %q", a, a.Password())
	}
	// The default idle limit is merged under a block that sets only the
	// password.
	if a.SessionHours != 12 {
		t.Errorf("session_hours = %d, want the default 12", a.SessionHours)
	}
}

// Every mistake in the block stops the start, and names the key.
func TestAdminUIFailures(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, yaml, want string
	}{
		{"both forms", "admin_ui: { password_env: ADMIN_PASSWORD, password_file: /f }", "admin_ui: set one of password_file or password_env, not both"},
		{"variable not set", "admin_ui: { password_env: NOPE }", "admin_ui: environment variable NOPE is not set"},
		{"variable empty", "admin_ui: { password_env: EMPTY }", "admin_ui: the secret from EMPTY is empty"},
		{"file unreadable", "admin_ui: { password_file: /no/such/admin-password }", "admin_ui: open /no/such/admin-password"},
		{"file empty", "admin_ui: { password_file: " + empty + " }", "admin_ui: the secret from " + empty + " is empty"},
		{"session_hours zero", "admin_ui: { password_env: ADMIN_PASSWORD, session_hours: 0 }", "admin_ui.session_hours: 0 is not between 1 and 168"},
		{"session_hours too long", "admin_ui: { password_env: ADMIN_PASSWORD, session_hours: 169 }", "admin_ui.session_hours: 169 is not between 1 and 168"},
		{"session_hours negative without a password", "admin_ui: { session_hours: -1 }", "admin_ui.session_hours: -1 is not between 1 and 168"},
		{"unknown key", "admin_ui: { password: hunter2 }", "field password not found"},
	}
	env := map[string]string{"ADMIN_PASSWORD": "s3cret-admin", "EMPTY": ""}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, "data: /d\n"+c.yaml+"\n", env)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not say %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "kissmirror.yaml") {
				t.Errorf("error %q does not name the file", err)
			}
			if strings.Contains(err.Error(), "s3cret-admin") {
				t.Errorf("error %q carries the password", err)
			}
		})
	}
	// The bounds themselves are valid.
	for _, hours := range []string{"1", "168"} {
		if _, err := loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD, session_hours: "+hours+" }\n", env); err != nil {
			t.Errorf("session_hours %s: %v", hours, err)
		}
	}
}

// adminUIFixture loads a configuration whose admin UI password comes from
// the environment.
func adminUIFixture(t *testing.T) *Config {
	t.Helper()
	cfg, err := loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD, session_hours: 6 }\n",
		map[string]string{"ADMIN_PASSWORD": "s3cret-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUI.Password() != "s3cret-admin" {
		t.Fatalf("password %q", cfg.AdminUI.Password())
	}
	return cfg
}

// The password never appears in anything fmt or slog writes (spec §4, §9).
func TestAdminUINeverPrintsItsPassword(t *testing.T) {
	cfg := adminUIFixture(t)
	a := cfg.AdminUI
	printed := []string{
		fmt.Sprintf("%v", a), fmt.Sprintf("%+v", a), fmt.Sprintf("%#v", a), fmt.Sprintf("%s", a), //nolint:staticcheck // what %s prints is the test
		fmt.Sprintf("%v", &a), fmt.Sprintf("%+v", &a), fmt.Sprintf("%#v", &a),
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", *cfg), fmt.Sprintf("%#v", *cfg),
	}
	for _, s := range printed {
		if strings.Contains(s, "s3cret-admin") {
			t.Errorf("the password was printed: %s", s)
		}
	}
	// Where the password comes from stays visible.
	if s := fmt.Sprintf("%v", a); !strings.Contains(s, "password_env") {
		t.Errorf("%q does not say where the password comes from", s)
	}
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	}
	for name, newHandler := range handlers {
		var b bytes.Buffer
		slog.New(newHandler(&b)).Info("config", "admin_ui", a, "pointer", &a, "config", cfg)
		if out := b.String(); strings.Contains(out, "s3cret-admin") {
			t.Errorf("the %s handler logged the password: %s", name, out)
		}
	}
}

// config show writes the block with the name of the variable or the file,
// never the secret, and its output loads back to the same block (spec §4).
func TestShowWritesTheAdminUIBlockWithoutItsPassword(t *testing.T) {
	cfg := adminUIFixture(t)
	out := show(t, cfg)
	if strings.Contains(out, "s3cret-admin") {
		t.Fatalf("Show printed the admin password:\n%s", out)
	}
	if !strings.Contains(out, "admin_ui:\n  password_env: ADMIN_PASSWORD\n  session_hours: 6\n") {
		t.Fatalf("Show lacks the admin_ui block:\n%s", out)
	}
	again, err := loadString(t, out, map[string]string{"ADMIN_PASSWORD": "s3cret-admin"})
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if again.AdminUI.Password() != "s3cret-admin" || again.AdminUI.SessionHours != 6 {
		t.Fatalf("admin_ui did not survive Show: %v", again.AdminUI)
	}

	// Off, the block still says its idle limit, so that a reload of the
	// output does not depend on a later version's default.
	off, err := loadString(t, "data: /d\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out = show(t, off)
	if !strings.Contains(out, "admin_ui:\n  session_hours: 12\n") {
		t.Fatalf("Show of an instance without the admin UI:\n%s", out)
	}
	again, err = loadString(t, out, nil)
	if err != nil || again.AdminUI.Enabled() {
		t.Fatalf("reload: %v, %v", again, err)
	}
}
