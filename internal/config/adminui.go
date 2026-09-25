package config

import (
	"errors"
	"fmt"
)

// The bounds of admin_ui.session_hours (step-3 spec §4). One hour is the
// shortest idle limit that lets an operator read a page and come back to it;
// a week is the absolute limit of a session (spec §6), so an idle limit
// beyond it would never apply.
const (
	minSessionHours = 1
	maxSessionHours = 168
)

// resolveAdminUI checks the `admin_ui` block of the step-3 spec §4 and reads
// its password.
//
// The password is read exactly like an upstream's auth (readSecret): a file
// is read whole with its trailing newline stripped, a variable is taken as it
// is, and an unreadable file, an unset variable or an empty secret stops the
// start. Neither form leaves the UI off, which is the default; both forms at
// once are refused, because the operator would otherwise have to guess which
// one signs them in.
//
// session_hours is checked whether or not a password is set, so that a
// mistake in a block prepared ahead of its secret is found the day it is
// written, not the day the UI is turned on.
//
// No error carries the password: readSecret names the variable or the file
// and never the value.
func resolveAdminUI(raw rawAdminUI, getenv func(string) (string, bool)) (AdminUI, error) {
	a := AdminUI{PasswordEnv: raw.PasswordEnv, PasswordFile: raw.PasswordFile, SessionHours: raw.SessionHours}
	if a.SessionHours < minSessionHours || a.SessionHours > maxSessionHours {
		return AdminUI{}, fmt.Errorf("admin_ui.session_hours: %d is not between %d and %d (the idle limit of a session, in hours)",
			a.SessionHours, minSessionHours, maxSessionHours)
	}
	switch count(a.PasswordEnv, a.PasswordFile) {
	case 0:
		return a, nil
	case 2:
		return AdminUI{}, errors.New("admin_ui: set one of password_file or password_env, not both")
	}
	secret, err := readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	if err != nil {
		return AdminUI{}, fmt.Errorf("admin_ui: %w", err)
	}
	a.SetPassword(secret)
	return a, nil
}
