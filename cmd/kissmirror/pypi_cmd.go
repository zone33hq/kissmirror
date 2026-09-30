package main

import (
	"fmt"
	"io"

	"github.com/zone33hq/kissmirror/internal/admin/hostedapi"
)

// The commands of hosted pypi repos (hosted spec §8.2, Plan Q rulings Q13,
// Q33): `pypi yank`, `pypi unyank` and `pypi delete`. PyPI has no client
// API for a yank, so it is an operator's, through the admin socket like
// `hold`; the running instance's hosted service marks every file of the
// release and audits it. A client deletes a file (DELETE of its URL, the
// delete level); `pypi delete` deletes a whole release, as an admin.

func init() {
	register("pypi", "yank, unyank or delete a release of a hosted pypi repo (yank, unyank, delete)", runPyPI)
}

const pypiUsage = `Usage: kissmirror pypi <command> <repo> <project> <version> [flags]

Commands:
  yank <repo> <project> <version>     mark every file of the version yanked (PEP 592): pip
                                      and uv skip it unless it is pinned with ==, so that
                                      lockfiles keep working
  unyank <repo> <project> <version>   clear the yank
  delete <repo> <project> <version>   delete every file of the release; their tombstones
                                      stand, so that no name of them is published again
                                      (kissmirror tombstone rm frees one)

The project and the version are normalised (PEP 503, PEP 440, trailing .0
segments dropped down to two, as 1, 1.0 and 1.0.0 are one release): Demo_Pkg
v1.0.0 names the unit demo-pkg==1.0 that ` + "`kissmirror retention plan`" + ` lists.

Flags:
  --reason text    why, one line, shown to pip and uv; optional (yank)` + socketFlags

func runPyPI(args []string, stdout, stderr io.Writer) int {
	c := newCLI("pypi", pypiUsage, stdout, stderr)
	reason := c.fs.String("reason", "", "why the version is yanked")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 4 {
		return c.usageError()
	}
	req := hostedapi.YankRequest{Repo: pos[1], Project: pos[2], Version: pos[3]}
	var res hostedapi.UnitResult
	switch pos[0] {
	case "yank":
		req.Reason = *reason
		err := c.post(hostedapi.PathYank, req, &res)
		return c.done(err, "%s in %s is yanked: pip and uv skip it unless it is pinned with ==", res.Unit, req.Repo)
	case "unyank":
		if *reason != "" {
			return c.usageError()
		}
		err := c.post(hostedapi.PathUnyank, req, &res)
		return c.done(err, "%s in %s is no longer yanked", res.Unit, req.Repo)
	case "delete":
		if *reason != "" {
			return c.usageError()
		}
		var del hostedapi.DeleteResult
		err := c.post(hostedapi.PathPyPIDelete, hostedapi.DeleteRequest{Repo: req.Repo, Project: req.Project, Version: req.Version}, &del)
		files := fmt.Sprintf("%d files", del.Files)
		if del.Files == 1 {
			files = "1 file"
		}
		return c.done(err, "%s in %s is deleted (%s): its file names are never published again", del.Unit, req.Repo, files)
	}
	return c.usageError()
}
