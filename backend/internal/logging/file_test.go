package logging

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheLogFileStartsAgainWhenItIsFull(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "app.log")
	for range 2 {
		file, err := OpenFile(path, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{"one\n", "two\n", "three\n"} {
			if _, err := file.Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{path: "two\nthree\n", path + ".1": "three\none\n"} {
		if content, err := os.ReadFile(name); err != nil || string(content) != want {
			t.Errorf("%s: %q %v", name, content, err)
		}
	}
	if _, err := OpenFile(filepath.Join(path, "x"), 10); err == nil {
		t.Error("no error")
	}
}
