package pypi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// The four spellings of the core-metadata key that have been in use: PEP 658
// named it dist-info-metadata, PEP 714 renamed it core-metadata, and the
// HTML attribute names travelled into some JSON documents. All four are read
// (spec §8.3).
var coreMetadataKeys = []string{"core-metadata", "dist-info-metadata", "data-core-metadata", "data-dist-info-metadata"}

// ParseJSON reads a PEP 691 project page. The document is kept whole in
// Page.JSON so that rendering can hand back everything this version does not
// understand; base is the page's own URL, against which file URLs are
// resolved.
func ParseJSON(body []byte, base *url.URL) (*Page, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("pypi: the JSON page could not be read: %w", err)
	}
	p := &Page{JSON: append(json.RawMessage(nil), body...)}
	if raw, ok := doc["name"]; ok {
		_ = json.Unmarshal(raw, &p.Name)
	}
	if raw, ok := doc["meta"]; ok {
		var meta struct {
			APIVersion string `json:"api-version"`
		}
		_ = json.Unmarshal(raw, &meta)
		p.Meta.APIVersion = meta.APIVersion
	}
	if raw, ok := doc["versions"]; ok {
		_ = json.Unmarshal(raw, &p.Versions)
	}
	raw, ok := doc["files"]
	if !ok {
		return p, nil // a project with no file is a page all the same
	}
	var files []json.RawMessage
	if err := json.Unmarshal(raw, &files); err != nil {
		return nil, fmt.Errorf("pypi: the JSON page has no readable file list: %w", err)
	}
	for _, rawFile := range files {
		f, err := parseJSONFile(rawFile, base)
		if err != nil {
			// One unreadable entry does not lose the rest of the page: a
			// client that cannot see a file falls back to another version,
			// where a 502 stops the install.
			continue
		}
		p.Files = append(p.Files, f)
	}
	return p, nil
}

// errNoFilename marks an entry that names no file, which nothing can be done
// with: it has no key, so it can neither be linked to nor stored.
var errNoFilename = errors.New("pypi: a file entry has no filename")

func parseJSONFile(raw json.RawMessage, base *url.URL) (File, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return File{}, err
	}
	f := File{raw: append(json.RawMessage(nil), raw...)}
	_ = json.Unmarshal(obj["filename"], &f.Filename)
	if f.Filename == "" {
		return File{}, errNoFilename
	}
	var href string
	_ = json.Unmarshal(obj["url"], &href)
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return File{}, err
	}
	abs, err := resolveFileURL(base, base, u)
	if err != nil {
		return File{}, err
	}
	f.URL = abs.String()
	_ = json.Unmarshal(obj["hashes"], &f.Hashes)
	_ = json.Unmarshal(obj["requires-python"], &f.RequiresPython)
	_ = json.Unmarshal(obj["size"], &f.Size)
	_ = json.Unmarshal(obj["upload-time"], &f.UploadTime)
	if v, ok := obj["gpg-sig"]; ok {
		var sig bool
		if json.Unmarshal(v, &sig) == nil {
			f.GPGSig = &sig
		}
	}
	f.Yanked, f.YankedReason = parseYanked(obj["yanked"])
	f.CoreMetadata = parseCoreMetadata(obj)
	return f, nil
}

// parseYanked reads the `yanked` key, which PEP 592 lets be either a boolean
// or the reason as a string.
func parseYanked(raw json.RawMessage) (bool, string) {
	if len(raw) == 0 {
		return false, ""
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, ""
	}
	var reason string
	if json.Unmarshal(raw, &reason) == nil && reason != "" {
		return true, reason
	}
	return false, ""
}

// parseCoreMetadata reads whichever of the four spellings the document uses.
// Like `yanked`, the value is a boolean or a map of hashes.
func parseCoreMetadata(obj map[string]json.RawMessage) *MetadataRef {
	for _, key := range coreMetadataKeys {
		raw, ok := obj[key]
		if !ok || len(raw) == 0 {
			continue
		}
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			if !b {
				return nil
			}
			return &MetadataRef{}
		}
		var hashes map[string]string
		if json.Unmarshal(raw, &hashes) == nil {
			return &MetadataRef{Hashes: hashes}
		}
	}
	return nil
}
