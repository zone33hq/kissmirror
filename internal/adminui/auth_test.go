package adminui

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

var ctx = context.Background()

func TestPasswordAuthenticatorAcceptsOnlyTheSecret(t *testing.T) {
	a := PasswordAuthenticator("correct horse")
	if !a.Authenticate(ctx, "correct horse") {
		t.Error("the configured password was refused")
	}
	for _, wrong := range []string{"", "correct", "correct horse ", "Correct horse", "correct horse battery"} {
		if a.Authenticate(ctx, wrong) {
			t.Errorf("%q was accepted", wrong)
		}
	}
}

// An empty secret is a UI that was never enabled (spec §4): it must not turn
// into a UI that accepts an empty password.
func TestPasswordAuthenticatorWithoutASecretRefusesEverything(t *testing.T) {
	a := PasswordAuthenticator("")
	for _, p := range []string{"", " ", "anything"} {
		if a.Authenticate(ctx, p) {
			t.Errorf("an empty secret accepted %q", p)
		}
	}
}

// The authenticator keeps a digest, not the secret: printing it, which a
// debugging session or a panic might do, shows nothing to copy (spec §9).
func TestPasswordAuthenticatorDoesNotHoldTheSecret(t *testing.T) {
	a := PasswordAuthenticator("s3cret-value")
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(format, a); strings.Contains(s, "s3cret-value") {
			t.Errorf("%s prints the secret: %s", format, s)
		}
	}
}
