package api

import (
	_ "embed"
	"net/http"
	"os"
	"path"
	"strconv"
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
	header := w.Header()
	header.Set("Cache-Control", "no-cache")
	if strings.HasPrefix(name, "assets/") {
		// The build puts a hash of the content in these names.
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	if packed, size := openPacked(root, name); packed != nil {
		defer func() { _ = packed.Close() }()
		header.Set("Vary", "Accept-Encoding")
		if acceptsGzip(r) {
			header.Set("Content-Encoding", "gzip")
			header.Set("Content-Length", strconv.FormatInt(size, 10))
			file = packed
		}
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	return true
}

// openPacked finds the compressed copy that the image build puts next to a file.
func openPacked(root *os.Root, name string) (*os.File, int64) {
	packed, err := root.Open(name + ".gz")
	if err != nil {
		return nil, 0
	}
	info, err := packed.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = packed.Close()
		return nil, 0
	}
	return packed, info.Size()
}

// acceptsGzip leaves out requests for a part of a file.
func acceptsGzip(r *http.Request) bool {
	if r.Header.Get("Range") != "" {
		return false
	}
	for _, encoding := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, weight, _ := strings.Cut(encoding, ";")
		if strings.TrimSpace(name) == "gzip" && strings.Trim(strings.TrimSpace(weight), "0.") != "q=" {
			return true
		}
	}
	return false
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
