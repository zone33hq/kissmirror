package authapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
)

// asCaller is the step-1 service as the socket's caller may use it: every
// call goes through authz.Admin with the caller of its context, so that a
// purge, an invalidate and a cleanup from the CLI are audited (§8.2) and
// fail closed (§8.4). It also speaks the admin API's error language: an
// audit log that cannot be written is admin.ErrUnavailable, which the API
// answers 503 like any state of the instance. The socket's caller is root,
// whom authz refuses nothing, so no other refusal needs a mapping.
type asCaller struct {
	az    *authz.Service
	inner admin.Service
}

var _ admin.Service = asCaller{}

// socket is the caller of a request that has none in its context: root, as
// the socket always is (§6.6).
var socket = authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}

func (a asCaller) svc(ctx context.Context) admin.Service {
	c, ok := authz.CallerFrom(ctx)
	if !ok {
		c = socket
	}
	return a.az.Admin(a.inner, c)
}

// adminErr maps authz's refusals onto the admin API's errors. authz cannot
// wrap them itself, since admin cannot import it.
func adminErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, authz.ErrAuditUnavailable):
		return fmt.Errorf("%w: %s", admin.ErrUnavailable, err.Error())
	}
	return err
}

func (a asCaller) Ready() bool { return a.inner.Ready() }

func (a asCaller) Objects(ctx context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	res, err := a.svc(ctx).Objects(ctx, q)
	return res, adminErr(err)
}

func (a asCaller) Search(ctx context.Context, text string, limit int, walk bool) (admin.ObjectsResult, error) {
	res, err := a.svc(ctx).Search(ctx, text, limit, walk)
	return res, adminErr(err)
}

func (a asCaller) Blobs(ctx context.Context, after string, limit int, walk bool) (admin.BlobsResult, error) {
	res, err := a.svc(ctx).Blobs(ctx, after, limit, walk)
	return res, adminErr(err)
}

func (a asCaller) Purge(ctx context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	res, err := a.svc(ctx).Purge(ctx, req)
	return res, adminErr(err)
}

func (a asCaller) Invalidate(ctx context.Context, req admin.InvalidateRequest) (admin.InvalidateResult, error) {
	res, err := a.svc(ctx).Invalidate(ctx, req)
	return res, adminErr(err)
}

func (a asCaller) Cleanup(ctx context.Context, reason string) (admin.CleanupResult, error) {
	res, err := a.svc(ctx).Cleanup(ctx, reason)
	return res, adminErr(err)
}
