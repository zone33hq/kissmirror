package hf

import (
	"net/http/httptest"
	"testing"
)

// The guard leaves no Xet signal and no Location off the mirror, whoever
// wrote them (U24).
func TestGuard(t *testing.T) {
	rec := httptest.NewRecorder()
	g := &guard{ResponseWriter: rec}
	h := g.Header()
	h.Set("X-Xet-Hash", "h")
	h.Set("x-xet-refresh-route", "r")
	h.Set("Link", `<https://huggingface.co/api/models/a/b/xet-read-token/x>; rel="xet-auth"`)
	h.Set("Location", "https://us.aws.cdn.hf.co/x")
	h.Set("ETag", `"e"`)
	g.Write([]byte("x"))
	got := rec.Result().Header
	for _, k := range []string{"X-Xet-Hash", "X-Xet-Refresh-Route", "Link", "Location"} {
		if got.Get(k) != "" {
			t.Errorf("%s: %s", k, got.Get(k))
		}
	}
	if got.Get("ETag") != `"e"` {
		t.Error("the ETag went")
	}
	for loc, ok := range map[string]bool{"/hf/a/b/resolve/x/y": true, "//cdn/x": false, `/\cdn`: false, "https://x/": false, "x": false} {
		if onMirror(loc) != ok {
			t.Errorf("onMirror(%s)", loc)
		}
	}
}

func TestContentDisposition(t *testing.T) {
	for file, want := range map[string]string{
		"config.json":        `inline; filename*=UTF-8''config.json; filename="config.json";`,
		"onnx/model.onnx":    `inline; filename*=UTF-8''model.onnx; filename="model.onnx";`,
		`dir/é "x".bin`:      `inline; filename*=UTF-8''%C3%A9%20%22x%22.bin; filename="_ _x_.bin";`,
		"default/train/0.pq": `inline; filename*=UTF-8''0.pq; filename="0.pq";`,
	} {
		if got := contentDisposition(file); got != want {
			t.Errorf("%s: %s", file, got)
		}
	}
}
