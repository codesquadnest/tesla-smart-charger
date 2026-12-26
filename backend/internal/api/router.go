package api

import (
	"errors"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/tesla"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/validate"
)

type handler func(w http.ResponseWriter, r *http.Request) error

// guard says who may call a route.
type guard int

const (
	// open is for anybody who can reach the port.
	open guard = iota
	// credentials needs Basic Auth and refuses everybody while it is not set up.
	credentials
	// credentialsIfSet needs Basic Auth once it is set up.
	credentialsIfSet
	// overloadToken needs the overload token once it is enabled.
	overloadToken
	// inHandler needs Basic Auth or the current overload token, which is in the body.
	inHandler
)

type route struct {
	method string
	path   string
	guard  guard
	handle handler
}

// match compares segment by segment; {name} takes one segment and {name...} the rest.
func (rt route) match(r *http.Request) bool {
	want := strings.Split(rt.path, "/")
	got := strings.Split(r.URL.Path, "/")
	for i, segment := range want {
		if name, rest := strings.CutSuffix(segment, "...}"); rest && len(got) > i {
			r.SetPathValue(name[1:], strings.Join(got[i:], "/"))
			return true
		}
		if i >= len(got) {
			return false
		}
		if strings.HasPrefix(segment, "{") {
			if got[i] == "" {
				return false
			}
			r.SetPathValue(segment[1:len(segment)-1], got[i])
		} else if segment != got[i] {
			return false
		}
	}
	return len(want) == len(got)
}

// httpError is an answer other than success. Detail is a text or a list of problems.
type httpError struct {
	status int
	detail any
	header map[string]string
}

func (e *httpError) Error() string { return http.StatusText(e.status) }

func refuse(status int, detail string) error { return &httpError{status: status, detail: detail} }

func reply(w http.ResponseWriter, status int, body any) error {
	content, err := jsonx.Marshal(body, "")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(content)
	return nil
}

func (a *API) fail(w http.ResponseWriter, err error) {
	var (
		answer   *httpError
		invalid  validate.Errors
		problem  settings.Problem
		teslaErr *tesla.Error
	)
	switch {
	case errors.As(err, &answer):
	case errors.As(err, &invalid):
		answer = &httpError{status: http.StatusUnprocessableEntity, detail: invalid}
	case errors.As(err, &problem):
		answer = &httpError{status: http.StatusBadRequest, detail: problem.Error()}
	case errors.As(err, &teslaErr):
		answer = &httpError{status: teslaErr.Status, detail: teslaErr.Detail}
		if answer.status == http.StatusRequestTimeout {
			// Browsers send a request again by themselves after a 408, so one click could
			// unlock a car several times.
			answer.status = http.StatusGatewayTimeout
		}
	default:
		a.Log.Errorf("Request failed: %v", err)
		answer = &httpError{status: http.StatusInternalServerError, detail: "Internal Server Error"}
	}
	for name, value := range answer.header {
		w.Header().Set(name, value)
	}
	_ = reply(w, answer.status, map[string]any{"detail": answer.detail})
}

// dispatch takes the first route that matches, in the order they are declared.
func (a *API) dispatch(w http.ResponseWriter, r *http.Request) {
	allowed := ""
	for _, rt := range a.routes {
		if !rt.match(r) {
			continue
		}
		if rt.method != r.Method {
			if allowed == "" {
				allowed = rt.method
			}
			continue
		}
		err := a.authorise(rt.guard, r)
		if err == nil {
			err = rt.handle(w, r)
		}
		if err != nil {
			a.fail(w, err)
		}
		return
	}
	if allowed == "" {
		a.fail(w, refuse(http.StatusNotFound, "Not Found"))
		return
	}
	a.fail(w, &httpError{
		status: http.StatusMethodNotAllowed, detail: "Method Not Allowed",
		header: map[string]string{"Allow": allowed},
	})
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(content []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(content)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// ServeHTTP answers one request, with the CORS headers on every answer.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &recorder{ResponseWriter: w}
	defer func() {
		if cause := recover(); cause != nil {
			a.Log.Errorf("Request crashed: %v\n%s", cause, debug.Stack())
			if rec.status == 0 {
				a.fail(rec, refuse(http.StatusInternalServerError, "Internal Server Error"))
			}
		}
		a.AccessLog.Infof(`%s - "%s %s %s" %d`, r.RemoteAddr, r.Method, r.URL.RequestURI(), r.Proto, rec.status)
	}()
	if a.cors.handle(rec, r) {
		return
	}
	a.dispatch(rec, r)
}
