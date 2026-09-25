package npm

import (
	"strings"
	"testing"
)

// TestTheScannerReadsWhatEncodingJSONReads: members and elements find the
// values a decoder finds, through escaped quotes, brackets inside strings,
// nesting, numbers and whitespace.
func TestTheScannerReadsWhatEncodingJSONReads(t *testing.T) {
	doc := ` { "a" : "x\"}]\\" , "b\u0022":{"c":[1,{"d":"]"}]},"n":-1.5e3,"t":true ,"z":null,"e":{},"l":[]} `
	at := strings.IndexByte(doc, '{')
	var got []string
	for _, m := range members([]byte(doc), at) {
		got = append(got, keyText(m.key)+"="+doc[m.start:m.end])
		if doc[m.at:m.at+len(m.key)] != string(m.key) {
			t.Errorf("the member %s does not start at its key", m.key)
		}
	}
	want := []string{`a="x\"}]\\"`, `b"={"c":[1,{"d":"]"}]}`, `n=-1.5e3`, `t=true`, `z=null`, `e={}`, `l=[]`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("members:\n got %q\nwant %q", got, want)
	}
	arr := `[ "a" ,{"b":[2]}, 3 ]`
	var els []string
	end := walkElements([]byte(arr), 0, func(start int) int {
		end := valueEnd([]byte(arr), start)
		els = append(els, arr[start:end])
		return end
	})
	if strings.Join(els, "|") != `"a"|{"b":[2]}|3` || end != len(arr) {
		t.Errorf("elements %q, end %d", els, end)
	}
	empty := walkElements([]byte(`[ ]`), 0, func(int) int { t.Error("an empty array has elements"); return 0 })
	if len(members([]byte(`{ }`), 0)) != 0 || empty != 3 {
		t.Error("an empty object or array has members")
	}
	for raw, name := range map[string]string{`"dist"`: "dist", `"d\u0069st"`: "dist", `"dist "`: "", `"dis"`: ""} {
		if got := keyIs([]byte(raw), "dist"); got != (name == "dist") {
			t.Errorf("keyIs(%s, dist) = %v", raw, got)
		}
	}
}
