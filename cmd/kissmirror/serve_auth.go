package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/zone33hq/kissmirror/internal/adminui"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// auditErrorEvery bounds the events of an audit log that cannot be written:
// one a minute says it, a thousand a minute would push every other event out
// of the ring.
const auditErrorEvery = time.Minute

// auditUnwritable is the event of an audit log that cannot be written (auth
// spec §8.4).
const auditUnwritable = "the audit log cannot be written: identity changes that grant or create, purges, invalidations, cleanup runs and sign-ins are refused until it can"

// auditUnrecorded is the event of a change that takes access away, applied
// although its record could not be written: action, target, actor. The log
// stream has the whole record.
const auditUnrecorded = "%s of %s by %s is applied, but the audit log could not record it; the log stream has the record"

// anonymousClosed is the warning of a start that recreated the anonymous
// group with no grants (auth spec §5.2, final review).
const anonymousClosed = "the anonymous group was missing and has been recreated with no grants: every repo now needs a token; grant anonymous read again if this instance was open"

// unrecordedEvent is the event of a change kept without its record. Only an
// admin sees it: it names who changed what, which the audit page shows to
// admins alone, and anonymous monitoring must not read the trail from the
// event ring instead (auth spec §6.5, §8.4).
func unrecordedEvent(r audit.Record) metrics.Event {
	return metrics.Event{Level: "error", AdminOnly: true, Message: fmt.Sprintf(auditUnrecorded, r.Action, r.Target, r.Actor)}
}

// openAuth opens what the auth step keeps in the data directory (auth spec
// §5, §8): the identities of <data>/auth and the audit log of <data>/audit,
// and builds the one decision point over them. It audits the built-in
// groups the store has just created, and the start itself.
//
// An identity record that cannot be read stops the start (§5.2): starting
// without it could open or close access silently. So does an audit log
// whose last line is whole but not a record, which `kissmirror audit verify`
// locates.
func openAuth(cfg *config.Config, data string, log *slog.Logger, reg *metrics.Registry, events *metrics.Events) (*authz.Service, *auth.FileStore, *audit.Log, error) {
	store, err := auth.OpenFileStore(filepath.Join(data, "auth"), time.Now)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, p := range store.Tightened() {
		log.Warn("auth: a directory was open to other users; it is now 0700", "path", p)
	}
	// A store holding records whose anonymous group is gone gets it back
	// closed (auth spec §5.2): an instance that was open now refuses every
	// client without a token. The operator is told, on the log and in an
	// event that only admins see, like the other identity events (final
	// review).
	if store.AnonymousClosed() {
		log.Warn(anonymousClosed)
		events.Add(metrics.Event{Level: "warn", AdminOnly: true, Message: anonymousClosed})
	}
	records := reg.Counter("kissmirror_audit_records_total", "Audit records written.")
	writeErrors := reg.Counter("kissmirror_audit_write_errors_total", "Audit records that could not be written.")
	// Both series exist from the start, at zero, so that an alert on the
	// errors has a series to watch before the first one.
	records.Add(0)
	writeErrors.Add(0)
	var lastEvent atomic.Int64
	auditLog, err := audit.Open(filepath.Join(data, "audit"), audit.Options{
		Logger: log, KeepDays: cfg.Auth.AuditKeepDays,
		OnWrite: func() { records.Inc() },
		OnWriteError: func() {
			writeErrors.Inc()
			now := time.Now()
			if last := lastEvent.Load(); now.UnixNano()-last >= int64(auditErrorEvery) && lastEvent.CompareAndSwap(last, now.UnixNano()) {
				events.Add(metrics.Event{Level: "error", Message: auditUnwritable})
			}
		},
		// A change that only takes access away is kept without its record
		// (§8.4 as amended, I7): each one is an event of its own, naming it,
		// since the audit page will never show it.
		OnUnrecorded: func(r audit.Record) { events.Add(unrecordedEvent(r)) },
	})
	if err != nil {
		return nil, nil, nil, err
	}
	// Where the chain stands at start (auth spec §19): a SIEM that sees seq
	// go back, or the head change between a stop and the next start, sees
	// a log that was wiped or edited while the instance was down.
	seq, head := auditLog.Head()
	log.Info("audit log opened", "seq", seq, "head", head)
	// Like auth/ above (final review).
	if auditLog.Tightened() {
		log.Warn("audit: a directory was open to other users; it is now 0700", "path", filepath.Join(data, "audit"))
	}
	az := authz.New(authz.Options{Store: store, Audit: auditLog, Config: cfg, PasswordIterations: passwordIterations})
	ctx := context.Background()
	if err := az.Bootstrap(ctx); err != nil {
		auditLog.Close()
		return nil, nil, nil, err
	}
	if err := recordStart(ctx, cfg, auditLog); err != nil {
		// The start is not refused for it: reads go on, and every change
		// that needs the log refuses itself (§8.4). The operator is told.
		log.Warn("the start could not be audited", "err", err)
		events.Add(metrics.Event{Level: "error", Message: auditUnwritable})
	}
	return az, store, auditLog, nil
}

// recordStart writes serve.start with the version and the hash of the
// effective configuration, `kissmirror config show` as bytes; and, before
// it, config.changed when that hash is not the last start's (§8.2), so that
// a change of repos, rules or auth settings is in the trail although the
// YAML is not audited itself.
func recordStart(ctx context.Context, cfg *config.Config, log *audit.Log) error {
	var shown bytes.Buffer
	if err := cfg.Show(&shown); err != nil {
		return fmt.Errorf("the configuration cannot be shown: %w", err)
	}
	sum := sha256.Sum256(shown.Bytes())
	hash := hex.EncodeToString(sum[:])
	system := audit.Record{Actor: auth.SystemName, ActorKind: string(auth.KindSystem), Via: audit.ViaSystem, Result: audit.ResultOK}

	last, _, err := log.Read(ctx, audit.Query{Action: audit.ActionServeStart, Limit: 1})
	if err != nil {
		return err
	}
	if len(last) == 1 {
		if prev, _ := last[0].Detail["config_hash"].(string); prev != hash {
			r := system
			r.Action, r.Detail = audit.ActionConfigChanged, map[string]any{"from": prev, "to": hash}
			if err := log.Write(ctx, r); err != nil {
				return err
			}
		}
	}
	r := system
	r.Action, r.Detail = audit.ActionServeStart, map[string]any{"version": buildinfo.Version, "config_hash": hash}
	return log.Write(ctx, r)
}

// The admin UI is the dashboard's Operator, and the dashboard reaches its
// session's caller and its top bar through these two interfaces: checked
// here, so that a change to either side is a compile error and not a page
// that silently shows the anonymous view.
var (
	_ dashboard.Callers   = (*adminui.UI)(nil)
	_ dashboard.Navigator = (*adminui.UI)(nil)
)
