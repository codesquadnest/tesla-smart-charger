// Package logging writes the application log without the tokens that addresses may contain.
package logging

import (
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"
)

var redactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)(/overload/?\?)[^\s"']+`), "${1}[redacted]"},
	{regexp.MustCompile(`(?i)([?&](?:token|code|state)=)[^&\s"']+`), "${1}[redacted]"},
	{regexp.MustCompile(`(/auth/result/)[^\s"'?]+`), "${1}[redacted]"},
}

// Redact removes from text the overload token and the codes of a Tesla sign-in.
func Redact(text string) string {
	for _, r := range redactions {
		text = r.pattern.ReplaceAllString(text, r.replacement)
	}
	return text
}

type Logger struct {
	mu    sync.Mutex
	debug bool
	out   []io.Writer
}

func New(debug bool, out ...io.Writer) *Logger {
	return &Logger{debug: debug, out: out}
}

func (l *Logger) Debugf(format string, args ...any) {
	if l.debug {
		l.write("DEBUG", format, args)
	}
}

func (l *Logger) Infof(format string, args ...any)  { l.write("INFO", format, args) }
func (l *Logger) Warnf(format string, args ...any)  { l.write("WARNING", format, args) }
func (l *Logger) Errorf(format string, args ...any) { l.write("ERROR", format, args) }

func (l *Logger) write(level, format string, args []any) {
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05 -0700"), level,
		Redact(fmt.Sprintf(format, args...)))
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, out := range l.out {
		_, _ = io.WriteString(out, line)
	}
}
