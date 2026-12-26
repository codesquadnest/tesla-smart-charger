package api

import (
	_ "embed"
	"net/http"
	"os"
	"path"
	"strings"
)

//go:embed openapi.json
var openAPI []byte

//go:embed docs.html
var docsPage string

//go:embed redoc.html
var redocPage string

func serveOpenAPI(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPI)
	return nil
}

func writePage(w http.ResponseWriter, page string) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
	return nil
}

func servePage(page string) handler {
	return func(w http.ResponseWriter, _ *http.Request) error { return writePage(w, page) }
}

// serveFile answers with a file of the built dashboard, and reports whether there is one.
// os.Root never leaves the folder, not even through a link.
func (a *API) serveFile(w http.ResponseWriter, r *http.Request, name string) bool {
	root, err := os.OpenRoot(a.Dashboard)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	return true
}

func (a *API) asset(w http.ResponseWriter, r *http.Request) error {
	if !a.serveFile(w, r, path.Join("assets", path.Clean("/"+r.PathValue("path")))) {
		return refuse(http.StatusNotFound, "Not Found")
	}
	return nil
}

func (a *API) index(w http.ResponseWriter, r *http.Request) error {
	if !a.serveFile(w, r, "index.html") {
		return refuse(http.StatusServiceUnavailable,
			"Dashboard not built. Run: cd dashboard && npm install && npm run build")
	}
	return nil
}

// dashboardFile serves index.html for the addresses that only the dashboard knows.
func (a *API) dashboardFile(w http.ResponseWriter, r *http.Request) error {
	name := path.Clean(r.PathValue("path"))
	outside := path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../")
	if !outside && (a.serveFile(w, r, name) || a.serveFile(w, r, "index.html")) {
		return nil
	}
	return refuse(http.StatusNotFound, "Not found")
}
