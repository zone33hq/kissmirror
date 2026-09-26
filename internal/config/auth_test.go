package config

import (
	"strings"
	"testing"
)

// The auth block defaults to the figures of the auth spec §10, and a block
// that sets one key keeps the defaults of the others.
func TestAuthSettingsDefaults(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	want := AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400}
	if cfg.Auth != want {
		t.Fatalf("auth: %+v, want %+v", cfg.Auth, want)
	}
	cfg, err = loadString(t, "data: /d\nauth: { token_default_days: 30 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want.TokenDefaultDays = 30
	if cfg.Auth != want {
		t.Fatalf("auth: %+v, want %+v", cfg.Auth, want)
	}
}

// Every value outside its range stops the start and names the key (spec
// §10); the bounds themselves are valid.
func TestAuthSettingsRanges(t *testing.T) {
	cases := []struct {
		name, yaml, want string
	}{
		{"default days zero", "auth: { token_default_days: 0 }", "auth.token_default_days: 0 is not between 1 and auth.token_max_days (365)"},
		{"default days above max", "auth: { token_default_days: 31, token_max_days: 30 }", "auth.token_default_days: 31 is not between 1 and auth.token_max_days (30)"},
		{"max days zero", "auth: { token_max_days: 0, token_default_days: 1 }", "auth.token_max_days: 0 is not between 1 and 3650"},
		{"max days too long", "auth: { token_max_days: 3651 }", "auth.token_max_days: 3651 is not between 1 and 3650"},
		{"password too short", "auth: { password_min_length: 7 }", "auth.password_min_length: 7 is not between 8 and 256"},
		{"password too long", "auth: { password_min_length: 257 }", "auth.password_min_length: 257 is not between 8 and 256"},
		{"keep days zero", "auth: { audit_keep_days: 0 }", "auth.audit_keep_days: 0 is not between 1 and 36500"},
		{"keep days too long", "auth: { audit_keep_days: 36501 }", "auth.audit_keep_days: 36501 is not between 1 and 36500"},
		{"unknown key", "auth: { enabled: false }", "field enabled not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, "data: /d\n"+c.yaml+"\n", nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not say %q", err, c.want)
			}
		})
	}
	for _, text := range []string{
		"auth: { token_default_days: 1, token_max_days: 1, password_min_length: 8, audit_keep_days: 1 }",
		"auth: { token_default_days: 3650, token_max_days: 3650, password_min_length: 256, audit_keep_days: 36500 }",
	} {
		if _, err := loadString(t, "data: /d\n"+text+"\n", nil); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// config show writes the block whole, and its output loads back to the same
// values whatever a later version defaults to.
func TestShowWritesTheAuthBlock(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nauth: { token_default_days: 30, audit_keep_days: 800 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	want := "auth:\n  token_default_days: 30\n  token_max_days: 365\n  password_min_length: 12\n  audit_keep_days: 800\n"
	if !strings.Contains(out, want) {
		t.Fatalf("Show lacks the auth block:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if again.Auth != cfg.Auth {
		t.Fatalf("auth did not survive Show: %+v, want %+v", again.Auth, cfg.Auth)
	}
}
