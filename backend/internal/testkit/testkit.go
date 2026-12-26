// Package testkit has the stand-ins that the tests of several packages share.
package testkit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
	"github.com/codesquadnest/tesla-smart-charger/backend/internal/settings"
)

// Sent is a request that left the app.
type Sent struct {
	Method string
	URL    string
	Token  string
	Body   string
}

// Reply is an answer. A Body that is a string is sent as it is, anything else as JSON.
type Reply struct {
	Status   int
	Body     any
	Location string
	Err      error
}

// ErrDown is a network failure.
var ErrDown = errors.New("connection refused")

// Net is a network whose only server is Answer. Without one, everything is unreachable.
type Net struct {
	mu     sync.Mutex
	answer func(Sent) Reply
	sent   []Sent
}

func (n *Net) Answer(answer func(Sent) Reply) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answer = answer
}

// Always gives the same answer to everything.
func (n *Net) Always(status int, body any) {
	n.Answer(func(Sent) Reply { return Reply{Status: status, Body: body} })
}

func (n *Net) Down() { n.Answer(nil) }

// Sent returns the requests so far and forgets them.
func (n *Net) Sent() []Sent {
	n.mu.Lock()
	defer n.mu.Unlock()
	sent := n.sent
	n.sent = nil
	return sent
}

func (n *Net) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	sent := Sent{Method: r.Method, URL: r.URL.String(), Token: r.Header.Get("Authorization"), Body: string(body)}
	n.mu.Lock()
	n.sent = append(n.sent, sent)
	answer := n.answer
	n.mu.Unlock()
	if answer == nil {
		return nil, ErrDown
	}
	reply := answer(sent)
	if reply.Err != nil {
		return nil, reply.Err
	}
	if reply.Status == 0 {
		reply.Status = http.StatusOK
	}
	content, isText := reply.Body.(string)
	if !isText {
		encoded, err := json.Marshal(reply.Body)
		if err != nil {
			return nil, err
		}
		content = string(encoded)
	}
	header := http.Header{}
	if reply.Location != "" {
		header.Set("Location", reply.Location)
	}
	return &http.Response{
		StatusCode: reply.Status, Status: fmt.Sprintf("%d %s", reply.Status, http.StatusText(reply.Status)),
		Header: header, Body: io.NopCloser(bytes.NewBufferString(content)), Request: r,
	}, nil
}

// Log is a log that a test can read while the app writes to it.
type Log struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *Log) Logger() *logging.Logger { return logging.New(true, l) }

// Store returns empty settings in a temporary folder.
func Store(t testing.TB) (*settings.Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "config")
	return OpenStore(t, dir), dir
}

func OpenStore(t testing.TB, dir string) *settings.Store {
	t.Helper()
	store, err := settings.Open(dir, filepath.Join(dir, "no_legacy.json"), (&Log{}).Logger())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// Update changes the settings or stops the test.
func Update(t testing.TB, store *settings.Store, values map[string]any) {
	t.Helper()
	if _, err := store.UpdateSystem(values); err != nil {
		t.Fatal(err)
	}
}

// Emeters is the answer of a Shelly EM with these watts on its channels.
func Emeters(watts ...float64) map[string]any {
	emeters := make([]any, len(watts))
	for i, w := range watts {
		emeters[i] = map[string]any{"power": w, "is_valid": true}
	}
	return map[string]any{"emeters": emeters}
}

// BreakFolder makes every save in dir fail until restore is called.
func BreakFolder(t testing.TB, dir string) (restore func()) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Rename(dir, dir+".away"))
	check(os.WriteFile(dir, nil, 0o600))
	return func() {
		check(os.Remove(dir))
		check(os.Rename(dir+".away", dir))
	}
}
