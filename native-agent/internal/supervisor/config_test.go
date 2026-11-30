package supervisor

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRejectInvalidConfiguration(t *testing.T) {
	for _, body := range []string{`[{"user":"root"}]`, `[{"unknown":true}]`, `[] []`} {
		if _, err := Load(strings.NewReader(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}
func TestConsoleValidation(t *testing.T) {
	r := Registry{"test": {}}
	for _, input := range []string{`{}`, `{"line":"a\nb"}`, `{"line":"x","extra":1}`, `{"line":"x"}{}`} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/servers/test/console", strings.NewReader(input))
		r.Handler().ServeHTTP(w, req)
		if w.Code != 400 {
			t.Errorf("accepted %s: %d", input, w.Code)
		}
	}
	if !validLine(strings.Repeat("a", 4095)) || validLine(strings.Repeat("a", 4096)) {
		t.Fatal("wrong atomic pipe write boundary")
	}
}
