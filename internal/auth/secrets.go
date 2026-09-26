package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Password hashing (spec §4.1, ruling 2): PBKDF2-HMAC-SHA256 from the
// standard library, a 16-byte random salt, a 32-byte key, written as
//
//	pbkdf2-sha256$<iterations>$<salt>$<key>
//
// with the salt and the key in unpadded standard base64. The iteration count
// is part of the hash, so that it can be raised later without invalidating a
// single password.
const (
	// DefaultIterations is the cost of a new hash: OWASP's figure for
	// PBKDF2-HMAC-SHA256.
	DefaultIterations = 600_000
	// maxIterations bounds what CheckPassword will compute for a hash read
	// from disk, so that a damaged record cannot hold a sign-in for minutes.
	maxIterations = 10_000_000
	hashScheme    = "pbkdf2-sha256"
	saltLen       = 16
	keyLen        = 32
)

var b64 = base64.RawStdEncoding

// HashPassword hashes a password at DefaultIterations.
func HashPassword(pw string) (string, error) { return hashPassword(pw, DefaultIterations) }

// HashPasswordCost hashes a password at a given cost. Only tests ask for
// less than DefaultIterations, to keep a suite that creates users fast.
func HashPasswordCost(pw string, iterations int) (string, error) {
	return hashPassword(pw, iterations)
}

func hashPassword(pw string, iterations int) (string, error) {
	if iterations < 1 || iterations > maxIterations {
		return "", fmt.Errorf("auth: %d iterations is out of range", iterations)
	}
	salt := make([]byte, saltLen)
	rand.Read(salt) // never fails (crypto/rand)
	key, err := pbkdf2.Key(sha256.New, pw, salt, iterations, keyLen)
	if err != nil {
		return "", fmt.Errorf("auth: %w", err)
	}
	return hashScheme + "$" + strconv.Itoa(iterations) + "$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(key), nil
}

// parseHash splits a hash into its cost, salt and key.
func parseHash(h string) (iterations int, salt, key []byte, ok bool) {
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return 0, nil, nil, false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1 || iterations > maxIterations {
		return 0, nil, nil, false
	}
	salt, err = b64.DecodeString(parts[2])
	if err != nil || len(salt) != saltLen {
		return 0, nil, nil, false
	}
	key, err = b64.DecodeString(parts[3])
	if err != nil || len(key) != keyLen {
		return 0, nil, nil, false
	}
	return iterations, salt, key, true
}

// ValidPasswordHash reports whether h is a hash CheckPassword can use.
func ValidPasswordHash(h string) bool {
	_, _, _, ok := parseHash(h)
	return ok
}

// CheckPassword reports whether pw is the password of hash h. The keys are
// compared in constant time; a malformed hash matches nothing.
func CheckPassword(h, pw string) bool {
	iterations, salt, want, ok := parseHash(h)
	if !ok {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iterations, keyLen)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// Tokens (spec §4.3, ruling 3): km_<owner>_<secret>, the secret being 32
// random bytes in unpadded base64url, 43 characters. The prefix and the owner
// let a secret scanner recognise a leaked token and say whose it is.
const (
	tokenPrefix = "km_"
	secretLen   = 43
	// idLen is the length of a token's public id: the first 12 hex digits of
	// its sha256.
	idLen = 12
)

// TokenPrefix begins every token: what tells a credential meant as a token,
// however mangled, from a password (auth spec §6.1 as amended, final review).
const TokenPrefix = tokenPrefix

// NewToken makes a token for owner. The secret is shown once and never
// stored; the store keeps the hash, and the id is public (an audit line can
// name a token nobody knows).
func NewToken(owner string) (secret, id, hash string, err error) {
	if !ValidName(owner) {
		return "", "", "", invalid("%q cannot own a token", owner)
	}
	b := make([]byte, 32)
	rand.Read(b) // never fails (crypto/rand)
	secret = tokenPrefix + owner + "_" + base64.RawURLEncoding.EncodeToString(b)
	hash = TokenHash(secret)
	return secret, hash[:idLen], hash, nil
}

// TokenHash is the hex sha256 of a token: what the store keeps and looks a
// token up by.
func TokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// TokenID is a token's public id: the first 12 hex digits of its hash.
func TokenID(secret string) string { return TokenHash(secret)[:idLen] }

// ParseToken reports whether s has the token format, and whose it says it
// is. The owner may hold '_' (the name grammar allows it), so the secret is
// read from the end: always the last 43 characters, after a '_'.
func ParseToken(s string) (owner string, ok bool) {
	n := len(s) - secretLen
	if n < len(tokenPrefix)+2 || !strings.HasPrefix(s, tokenPrefix) || s[n-1] != '_' {
		return "", false
	}
	for i := n; i < len(s); i++ {
		if !base64URLChar(s[i]) {
			return "", false
		}
	}
	owner = s[len(tokenPrefix) : n-1]
	if !ValidName(owner) {
		return "", false
	}
	return owner, true
}

func base64URLChar(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}
