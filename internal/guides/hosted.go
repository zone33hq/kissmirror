package guides

import (
	_ "embed"
	"text/template"
)

// HostedPath is the Hosted guide's page, beside the Tokens guide (Plan P
// ruling R23).
const HostedPath = Path + "hosted"

//go:embed hosted.tmpl
var hostedTmpl string

// hostedTemplate is the Hosted guide: text, like the Tokens guide, since
// what it renders are commands and a configuration copied as they stand.
var hostedTemplate = template.Must(template.New("hosted").Parse(hostedTmpl))

// hostedSnippets are the Hosted guide's snippets, in the order shown.
var hostedSnippets = []pageSnippet{
	{"hosted.token", "A service account and a token scoped to the repo it publishes to", "bash"},
	{"hosted.layout", "One repo per lifecycle", "yaml"},
	{"hosted.retention", "Retention: the dry run, then a pass", "bash"},
	{"hosted.pypi", "A pypi repo: yank a version, hold one", "bash"},
	{"hosted.npm", "An npm repo: hold a version, lift a tombstone", "bash"},
	{"hosted.oci", "An oci repo: plan, hold a tag, remove an immutable one", "bash"},
	{"hosted.backup", "Back up the data directory", "bash"},
	{"hosted.restore", "Restore it", "bash"},
}

// HostedGuide is the guide of every hosted repo, whatever its format
// (hosted spec §10, Plan P ruling R23): publishing with tokens scoped by
// --repos, laying repos out by lifecycle, retention and its dry run, backups
// of what is an original, and the token /_metrics needs once a hosted repo
// exists. d.Repo is not read.
func HostedGuide(d Data) (Guide, error) {
	return pageGuide(hostedTemplate, "hosted", "Hosted repos", hostedSnippets, pageViewFor(d))
}
