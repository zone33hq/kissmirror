//go:build !linux && !darwin

package main

import "errors"

func isTerminal() bool { return false }

func echo(bool) error { return errors.New("no terminal support on this system") }
