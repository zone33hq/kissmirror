package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

// decodeStatus reads a /_status document as the runner does.
func decodeStatus(t *testing.T, text string) Status {
	t.Helper()
	var st Status
	if err := json.Unmarshal([]byte(text), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// The real document decodes into the subset: the fields the runner reads
// have the names the product writes (internal/dashboard/status.go).
func TestStatusDecodesTheRealDocument(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json"))
	if st.Version != "dev" {
		t.Errorf("version = %q", st.Version)
	}
	if st.Store.DiskFreeBytes != 519757791232 || st.Store.BlobSavedBytes != 4092947 {
		t.Errorf("store = %+v", st.Store)
	}
	if len(st.Repos) != 9 {
		t.Fatalf("%d repos, want 9", len(st.Repos))
	}
	var docker StatusRepo
	for _, r := range st.Repos {
		if !r.Configured {
			t.Errorf("repo %s decoded as not configured", r.Name)
		}
		if r.Name == "docker" {
			docker = r
		}
	}
	if docker.Format != "oci" || len(docker.Upstreams) != 1 {
		t.Fatalf("docker = %+v", docker)
	}
	up := docker.Upstreams[0]
	if up.Name != "docker.io" || up.BreakerOpen || up.LastError != "" {
		t.Errorf("docker upstream = %+v", up)
	}
	if up.RateLimitRemaining == nil || *up.RateLimitRemaining != 98 {
		t.Errorf("docker ratelimit_remaining = %v, want 98", up.RateLimitRemaining)
	}
}

func TestStatusFormats(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json"))
	want := map[string][]string{
		"oci":  {"docker", "ecr-public", "gcr", "ghcr", "k8s", "mcr", "quay"},
		"pypi": {"pypi"},
		"raw":  {"golang"},
	}
	if got := st.Formats(); !reflect.DeepEqual(got, want) {
		t.Errorf("Formats() = %v, want %v", got, want)
	}
}

// A repo that has left the configuration still appears while its files are
// in the store, and a format only it had is not served: the runner must not
// plan a build against it.
func TestStatusFormatsSkipsUnconfiguredRepos(t *testing.T) {
	st := decodeStatus(t, `{"repos": [
		{"name": "b", "format": "raw", "configured": true, "upstreams": []},
		{"name": "old-npm", "format": "npm", "configured": false, "upstreams": []},
		{"name": "a", "format": "raw", "configured": true, "upstreams": [
			{"name": "up", "breaker_open": true, "last_error": "dial tcp: connection refused"}]}
	]}`)
	want := map[string][]string{"raw": {"a", "b"}}
	if got := st.Formats(); !reflect.DeepEqual(got, want) {
		t.Errorf("Formats() = %v, want %v", got, want)
	}
	up := st.Repos[2].Upstreams[0]
	if !up.BreakerOpen || up.LastError != "dial tcp: connection refused" || up.RateLimitRemaining != nil {
		t.Errorf("upstream = %+v", up)
	}
}
