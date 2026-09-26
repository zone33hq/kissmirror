package main

import (
	"net/http"
	"os"
)

// tokenEnv is where every phase finds the token it sends, when there is
// one: the benchmark of auth spec §12.1 (acceptance criterion 8) runs the
// cache-hit load with a Bearer token on every request, against an instance
// whose anonymous group reads nothing. An environment variable rather than
// a flag, because a flag's value is in every `ps`, and it is the variable
// the guides read the token from.
const tokenEnv = "KISSMIRROR_TOKEN"

// authorization is the Authorization header of every request, "" for none.
// dispatch sets it from tokenEnv before any phase starts, and nothing writes
// it after: it is the one piece of process-wide state, because every
// request of every phase carries it.
var authorization string

// setAuthorization reads tokenEnv.
func setAuthorization() {
	authorization = ""
	if tok := os.Getenv(tokenEnv); tok != "" {
		authorization = "Bearer " + tok
	}
}

// authorize puts the token on a request. Setting one header on a request
// the phase builds anyway costs nothing next to the request itself, so the
// figures with and without a token compare the mirror, not the client.
func authorize(req *http.Request) {
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
}
