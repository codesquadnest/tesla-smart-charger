package logging_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/logging"
)

func TestTokenIsRedacted(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	log := logging.New(false, &out)
	log.Warnf("http://host/x?a=1&token=s3cret&b=2")
	log.Warnf("failed: %s", "http://host/overload?token=s3cret")
	log.Errorf("failed: %v", errors.New("/overload?a=1&token=s3cret"))
	log.Infof("%v", map[string]string{"url": "/overload?TOKEN=s3cret"})
	log.Infof("%s", "/overload?%74oken=s3cret")

	got := out.String()
	if strings.Contains(got, "s3cret") {
		t.Errorf("the token is in the log: %s", got)
	}
	if !strings.Contains(got, "/x?a=1&token=[redacted]&b=2") {
		t.Errorf("other parameters must be kept: %s", got)
	}
}

func TestDebugIsOffByDefault(t *testing.T) {
	t.Parallel()
	var quiet, verbose bytes.Buffer
	logging.New(false, &quiet).Debugf("details")
	logging.New(true, &verbose).Debugf("details")
	if quiet.Len() != 0 || !strings.Contains(verbose.String(), "[DEBUG] details") {
		t.Errorf("quiet=%q verbose=%q", quiet.String(), verbose.String())
	}
}
