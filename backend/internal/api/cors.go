package api

import (
	"net/http"
	"slices"
	"strings"
)

const corsMethods = "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT"

// cors lets the listed origins call the API from a browser. Browsers refuse credentials for a
// wildcard origin, so those are only allowed when the origins are listed.
type cors struct {
	origins  []string
	wildcard bool
}

func newCORS(origins []string) cors {
	return cors{origins: origins, wildcard: slices.Contains(origins, "*")}
}

// handle sets the headers of a request from another origin and answers it if it is a
// preflight.
func (c cors) handle(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	header := w.Header()
	allowed := c.wildcard || slices.Contains(c.origins, origin)
	if c.wildcard {
		header.Set("Access-Control-Allow-Origin", "*")
	} else {
		header.Set("Access-Control-Allow-Credentials", "true")
		header.Add("Vary", "Origin")
		if allowed {
			header.Set("Access-Control-Allow-Origin", origin)
		}
	}
	method := r.Header.Get("Access-Control-Request-Method")
	if r.Method != http.MethodOptions || method == "" {
		return false
	}
	header.Set("Access-Control-Allow-Methods", corsMethods)
	header.Set("Access-Control-Max-Age", "600")
	if requested := r.Header.Get("Access-Control-Request-Headers"); requested != "" {
		header.Set("Access-Control-Allow-Headers", requested)
	}
	var failures []string
	if !allowed {
		failures = append(failures, "origin")
	}
	if !slices.Contains(strings.Split(corsMethods, ", "), method) {
		failures = append(failures, "method")
	}
	header.Set("Content-Type", "text/plain; charset=utf-8")
	if failures != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("Disallowed CORS " + strings.Join(failures, ", ")))
		return true
	}
	_, _ = w.Write([]byte("OK"))
	return true
}
