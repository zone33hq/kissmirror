package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// The name grammar of spec §4.1, and its reserved names.
func TestValidName(t *testing.T) {
	good := []string{"a", "alice", "ci-build", "agent.ops", "a_b", "0", strings.Repeat("a", 63), "admins"}
	bad := []string{"", "Alice", "-a", ".a", "_a", "a/b", "a b", "é", strings.Repeat("a", 64),
		"root", "anonymous", "system", "a:b", "a\x00"}
	for _, n := range good {
		if !ValidName(n) {
			t.Errorf("ValidName(%q) = false", n)
		}
	}
	for _, n := range bad {
		if ValidName(n) {
			t.Errorf("ValidName(%q) = true", n)
		}
	}
	// A group has the same grammar, and the built-in anonymous is one.
	for _, n := range []string{"anonymous", "admins", "dev"} {
		if !ValidGroupName(n) {
			t.Errorf("ValidGroupName(%q) = false", n)
		}
	}
	for _, n := range []string{"", "Dev", "_x", "a/b"} {
		if ValidGroupName(n) {
			t.Errorf("ValidGroupName(%q) = true", n)
		}
	}
}

// Levels are ordered and spelled read, write, delete (ruling 4).
func TestLevels(t *testing.T) {
	if !(None < Read && Read < Write && Write < Delete) {
		t.Fatal("levels are not ordered")
	}
	for _, l := range []Level{None, Read, Write, Delete} {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		var back Level
		if err := json.Unmarshal(b, &back); err != nil || back != l {
			t.Errorf("%v: %s, back %v, %v", l, b, back, err)
		}
		if p, err := ParseLevel(l.String()); err != nil || p != l {
			t.Errorf("ParseLevel(%q) = %v, %v", l.String(), p, err)
		}
	}
	if s := Write.String(); s != "write" {
		t.Errorf("Write = %q", s)
	}
	for _, s := range []string{"", "Read", "admin", "rw"} {
		if _, err := ParseLevel(s); err == nil {
			t.Errorf("ParseLevel(%q) accepted", s)
		}
	}
	grants := map[string]Level{"*": Read, "pypi": Delete}
	b, _ := json.Marshal(grants)
	if string(b) != `{"*":"read","pypi":"delete"}` {
		t.Errorf("grants encode as %s", b)
	}
}

// The hash format of ruling 2, a round trip, a wrong password and every
// malformed hash.
func TestPasswords(t *testing.T) {
	h, err := hashPassword("correct horse battery", 1000)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "1000" || len(parts[2]) != 22 || len(parts[3]) != 43 {
		t.Fatalf("hash %q", h)
	}
	if !CheckPassword(h, "correct horse battery") {
		t.Fatal("the password does not check against its own hash")
	}
	if CheckPassword(h, "correct horse batterY") || CheckPassword(h, "") {
		t.Fatal("a wrong password checks")
	}
	again, _ := hashPassword("correct horse battery", 1000)
	if again == h {
		t.Fatal("two hashes of one password are equal: no salt")
	}
	for _, bad := range []string{"", "x", "pbkdf2-sha256$1000$", parts[0] + "$abc$" + parts[2] + "$" + parts[3],
		"pbkdf2-sha1$1000$" + parts[2] + "$" + parts[3], parts[0] + "$0$" + parts[2] + "$" + parts[3],
		parts[0] + "$1000$!!$" + parts[3], parts[0] + "$1000$" + parts[2] + "$" + parts[3][:10],
		parts[0] + "$99999999999$" + parts[2] + "$" + parts[3]} {
		if CheckPassword(bad, "correct horse battery") {
			t.Errorf("malformed hash %q checks", bad)
		}
		if ValidPasswordHash(bad) {
			t.Errorf("ValidPasswordHash(%q) = true", bad)
		}
	}
	if !ValidPasswordHash(h) {
		t.Error("ValidPasswordHash of a real hash is false")
	}
	// The production cost is the one of ruling 2.
	full, err := HashPassword("x")
	if err != nil || !strings.HasPrefix(full, "pbkdf2-sha256$600000$") {
		t.Fatalf("HashPassword: %q, %v", full, err)
	}
}

// The token format of spec §4.3 and ruling 3: the owner survives, even with
// the '_' the name grammar allows, and the id and the hash are the sha256's.
func TestTokens(t *testing.T) {
	for _, owner := range []string{"alice", "ci_build", "a", "x_y_z", strings.Repeat("b", 63)} {
		secret, id, hash, err := NewToken(owner)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(secret, "km_"+owner+"_") || len(secret) != len("km_")+len(owner)+1+43 {
			t.Fatalf("secret %q", secret)
		}
		sum := sha256.Sum256([]byte(secret))
		if hash != hex.EncodeToString(sum[:]) || id != hash[:12] || TokenID(secret) != id || TokenHash(secret) != hash {
			t.Fatalf("id %q, hash %q", id, hash)
		}
		got, ok := ParseToken(secret)
		if !ok || got != owner {
			t.Fatalf("ParseToken(%q) = %q, %v", secret, got, ok)
		}
	}
	a, _, _, _ := NewToken("alice")
	b, _, _, _ := NewToken("alice")
	if a == b {
		t.Fatal("two tokens are equal")
	}
	tail := strings.Repeat("A", 43)
	for _, bad := range []string{"", "km_", "km_alice", "km__" + tail, "km_alice_" + tail[:42], "km_alice_" + tail + "A",
		"KM_alice_" + tail, "km_Alice_" + tail, "km_root_" + tail, "km_alice-" + tail, "km_alice_" + tail[:42] + "=",
		"km_alice_" + tail[:42] + "+", "xkm_alice_" + tail, "km_alice_ " + tail[1:]} {
		if owner, ok := ParseToken(bad); ok {
			t.Errorf("ParseToken(%q) = %q, true", bad, owner)
		}
	}
	if owner, ok := ParseToken("km_alice_" + tail); !ok || owner != "alice" {
		t.Errorf("a well-formed token: %q, %v", owner, ok)
	}
}

// Whatever the input, ParseToken never panics, and what it accepts is a
// valid owner followed by 43 characters of base64url.
func FuzzParseToken(f *testing.F) {
	f.Add("km_alice_" + strings.Repeat("A", 43))
	f.Add("km_a_b_" + strings.Repeat("-", 43))
	f.Add("km_")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		owner, ok := ParseToken(s)
		if !ok {
			return
		}
		if !ValidName(owner) || s != "km_"+owner+"_"+s[len(s)-secretLen:] {
			t.Fatalf("ParseToken(%q) accepted owner %q", s, owner)
		}
	})
}

// Grant repo names: a repo name or '*'.
func FuzzValidGrantRepo(f *testing.F) {
	for _, s := range []string{"*", "pypi", "v2", "", "**", "a*"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ValidGrantRepo(s) && s != "*" && strings.ContainsAny(s, "*/\\. \x00") {
			t.Fatalf("ValidGrantRepo(%q) = true", s)
		}
	})
}
