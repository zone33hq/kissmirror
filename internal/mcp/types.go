package mcp

import (
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/dashboard"
)

// The inputs and answers of the tools of spec §9.2. The SDK derives each
// tool's JSON schemas from these types, and checks every answer against its
// schema before it leaves: a field whose JSON is not what its Go type says
// (auth.Level marshals as text) would fail that check, which is why the
// access answer spells its levels as strings of its own.
//
// Names that come from upstreams — packages, images, files, tags — are only
// ever values of these fields (spec §9.3): no answer carries a sentence
// with one of them inside.

// StatusIn takes nothing.
type StatusIn struct{}

// StatusOut is the instance as /_status shows it, cut to the repos the
// caller can read.
type StatusOut struct {
	Version           string             `json:"version"`
	StartedAt         time.Time          `json:"started_at"`
	UptimeSeconds     float64            `json:"uptime_seconds"`
	IndexReady        bool               `json:"index_ready" jsonschema:"false while the index is being rebuilt: listings and searches are then empty"`
	LowDisk           bool               `json:"low_disk" jsonschema:"true when what is not held is proxied, not cached"`
	DownloadsInFlight int                `json:"downloads_in_flight"`
	Store             dashboard.StoreDoc `json:"store"`
	Repos             []RepoState        `json:"repos"`
	Truncated         bool               `json:"truncated,omitempty"`
}

// RepoState is one repo's upstreams: breaker, last error, pull budget.
type RepoState struct {
	Name              string                  `json:"name"`
	Format            string                  `json:"format"`
	DownloadsInFlight int                     `json:"downloads_in_flight"`
	Upstreams         []dashboard.UpstreamDoc `json:"upstreams"`
}

// EventsIn filters the event ring.
type EventsIn struct {
	Since string `json:"since,omitempty" jsonschema:"only the events at or after this time, RFC 3339 (2026-09-25T14:00:00Z)"`
}

// EventsOut is the event ring, newest first.
type EventsOut struct {
	Events    []dashboard.EventDoc `json:"events"`
	Truncated bool                 `json:"truncated,omitempty"`
}

// ReposIn pages the repos.
type ReposIn struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"the cursor of the previous answer, to continue it"`
}

// ReposOut is the figures of every readable repo, as /_status has them.
type ReposOut struct {
	Repos     []RepoEntry `json:"repos"`
	Truncated bool        `json:"truncated,omitempty"`
	Cursor    string      `json:"cursor,omitempty"`
}

// RepoEntry is a repo's /_status document and, for a tunnel repo, its hosts
// as the configuration allows them, so that an agent answering "can this
// reach api.stripe.com?" has the list at hand (tunnel spec §9.4).
type RepoEntry struct {
	dashboard.RepoDoc
	Hosts []string `json:"hosts,omitempty"`
}

// SearchIn selects cached objects.
type SearchIn struct {
	Repo   string `json:"repo,omitempty" jsonschema:"the repo to list; without it the search covers every repo you can read"`
	Name   string `json:"name,omitempty" jsonschema:"a part of the key or package name, or with a repo a glob of the key where * matches anything"`
	Cursor string `json:"cursor,omitempty" jsonschema:"the cursor of the previous answer, to continue it"`
}

// SearchOut is one page of objects. Cursor is set when there are more.
type SearchOut struct {
	Objects   []admin.Object `json:"objects"`
	Truncated bool           `json:"truncated,omitempty"`
	Cursor    string         `json:"cursor,omitempty"`
}

// ObjectIn names one object.
type ObjectIn struct {
	Repo     string `json:"repo"`
	Key      string `json:"key" jsonschema:"the object's key, as search answers it"`
	Upstream string `json:"upstream,omitempty" jsonschema:"one upstream's copy; without it every upstream's"`
}

// ObjectOut is every copy of the key: one per upstream that holds it.
type ObjectOut struct {
	Objects []admin.Object `json:"objects"`
}

// GuideIn names a repo and one of its environments.
type GuideIn struct {
	Repo string `json:"repo"`
	Env  string `json:"env,omitempty" jsonschema:"the environment (pip, uv, npm, dockerd...); without it the answer lists them"`
}

// GuideOut is one guide as /_guides/ shows it, or the repo's environments.
type GuideOut struct {
	Repo     string    `json:"repo"`
	Format   string    `json:"format"`
	Envs     []string  `json:"envs,omitempty"`
	Env      string    `json:"env,omitempty"`
	Title    string    `json:"title,omitempty"`
	Purpose  string    `json:"purpose,omitempty"`
	Snippets []Snippet `json:"snippets,omitempty"`
	Check    string    `json:"check,omitempty"`
	Pitfalls []string  `json:"pitfalls,omitempty"`
}

// Snippet is one thing to copy, under the identifier the client matrix
// runs it by.
type Snippet struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Lang  string `json:"lang"`
	Body  string `json:"body"`
}

// AccessIn names whose rights to show.
type AccessIn struct {
	Target string `json:"target" jsonschema:"a user or service account name, or a token id"`
}

// AccessOut is authz.AccessReport with its levels spelled out.
type AccessOut struct {
	Principal  auth.Principal `json:"principal"`
	Disabled   bool           `json:"disabled"`
	TokenState string         `json:"token_state,omitempty"`
	Groups     []string       `json:"groups"`
	Admin      bool           `json:"admin"`
	AdminGroup string         `json:"admin_group,omitempty"`
	Repos      []RepoLevel    `json:"repos"`
	Dormant    []RepoLevel    `json:"dormant" jsonschema:"grants on repos that are not configured: they grant nothing until the repo is back"`
}

// RepoLevel is one repo's level and the group that grants it.
type RepoLevel struct {
	Repo   string `json:"repo"`
	Format string `json:"format,omitempty"`
	Level  string `json:"level" jsonschema:"none, read, write or delete"`
	Group  string `json:"group,omitempty"`
}

// AuditIn filters the audit log (spec §8.5).
type AuditIn struct {
	Actor  string `json:"actor,omitempty"`
	Action string `json:"action,omitempty" jsonschema:"an action, or a prefix ending in a dot: token. is every token action"`
	Result string `json:"result,omitempty" jsonschema:"ok, refused or failed"`
	Since  string `json:"since,omitempty" jsonschema:"RFC 3339, inclusive"`
	Until  string `json:"until,omitempty" jsonschema:"RFC 3339, exclusive"`
	Cursor string `json:"cursor,omitempty" jsonschema:"the cursor of the previous answer, to continue it"`
}

// AuditOut is one page of records, newest first.
type AuditOut struct {
	Records   []audit.Record `json:"records"`
	Truncated bool           `json:"truncated,omitempty"`
	Cursor    string         `json:"cursor,omitempty"`
}
