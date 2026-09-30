package main

import (
	"fmt"
	"io"

	"github.com/zone33hq/kissmirror/internal/admin/hostedapi"
)

// The command of hosted oci repos (Plan S rulings S12, S14, S27): `oci
// delete`, an admin's delete of a unit. The clients push, tag and delete
// (docker push, crane tag, crane delete, at the write and delete levels);
// what they cannot do is remove a tag immutable_tags covers, which this
// command does, through the admin socket like `hold`; the running
// instance's hosted service deletes and audits.

func init() {
	register("oci", "delete a unit of a hosted oci repo, an immutable tag included (delete)", runOCI)
}

const ociUsage = `Usage: kissmirror oci delete <repo> <unit>

Deletes a unit of a hosted oci repo, as ` + "`kissmirror retention plan`" + ` lists it:
  <image>:<tag>                 the tag goes, then its manifest unless another
                                tag, an index of the image, its subject (a
                                referrer goes with its subject) or a hold
                                keeps it
  <image>@sha256:<hex>          the manifest's tags go, then the manifest;
                                refused while it is held or an index of the
                                image lists it
A manifest goes with the child manifests and referrers nothing else keeps.
immutable_tags does not stop an admin: this is how an immutable tag is
removed. Nothing leaves a tombstone: the same digest can be pushed again.
The layers go at the blob collection of the nightly pass, once no manifest
references them, 24 h after their upload at the earliest.

Examples:
  kissmirror oci delete images team/app:1.2
  kissmirror oci delete images team/app@sha256:<64 hex digits>` + socketFlags

func runOCI(args []string, stdout, stderr io.Writer) int {
	c := newCLI("oci", ociUsage, stdout, stderr)
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 3 || pos[0] != "delete" {
		return c.usageError()
	}
	var res hostedapi.OCIDeleteResult
	err := c.post(hostedapi.PathOCIDelete, hostedapi.OCIDeleteRequest{Repo: pos[1], Unit: pos[2]}, &res)
	return c.done(err, "%s in %s is deleted (%s)", res.Unit, res.Repo, manifestsText(res.Manifests))
}

// manifestsText says how many manifests a delete removed: none is a tag
// whose manifest something else still keeps.
func manifestsText(n int) string {
	switch n {
	case 0:
		return "its manifest stays: another tag, an index, its subject or a hold keeps it"
	case 1:
		return "1 manifest"
	}
	return fmt.Sprintf("%d manifests", n)
}
