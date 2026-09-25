package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	t.Setenv("KISSMIRROR_DEMO_DASHBOARD", "http://localhost:18080/")
	o, err := parseFlags([]string{"--quick", "--keep"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !o.quick || !o.keep || o.plain || o.workloads != "/demo/workloads" || o.out != "/demo/out" ||
		o.mirror != "http://kissmirror:8080" || o.buildkit != "tcp://buildkit:1234" || o.dashboard != "http://localhost:18080/" {
		t.Errorf("options = %+v", o)
	}
	var stderr strings.Builder
	if _, err := parseFlags([]string{"full"}, &stderr); err == nil || !strings.Contains(stderr.String(), `unexpected argument "full"`) {
		t.Errorf("a stray argument: %v, %q", err, stderr.String())
	}
	if code := realMain([]string{"--nope"}, io.Discard, io.Discard); code != 2 {
		t.Errorf("a bad flag exits %d", code)
	}
}

func TestExitCode(t *testing.T) {
	r := &runner{}
	for _, tc := range []struct {
		cause error
		want  int
	}{
		{nil, 7},
		{errors.New("other"), 7},
		{interrupted{sig: syscall.SIGINT}, 130},
		{interrupted{sig: syscall.SIGTERM}, 143},
		{interrupted{sig: os.Interrupt}, 130},
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		if tc.cause != nil {
			cancel(tc.cause)
		}
		if got := r.exitCode(ctx, 7); got != tc.want {
			t.Errorf("cause %v: exit %d, want %d", tc.cause, got, tc.want)
		}
		cancel(nil)
	}
}

func TestWatchSignals(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	sigs := make(chan os.Signal, 1)
	done := make(chan struct{})
	go func() { watchSignals(ctx, sigs, cancel); close(done) }()
	sigs <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchSignals did not return")
	}
	var in interrupted
	if !errors.As(context.Cause(ctx), &in) || in.sig != syscall.SIGTERM {
		t.Errorf("cause = %v", context.Cause(ctx))
	}

	// It also returns when the run ends without a signal.
	ctx2, cancel2 := context.WithCancelCause(context.Background())
	done2 := make(chan struct{})
	go func() { watchSignals(ctx2, make(chan os.Signal), cancel2); close(done2) }()
	cancel2(nil)
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("watchSignals outlived its run")
	}
}
