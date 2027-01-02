package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatHighlightExport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/api/chat/highlights?export=1" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"workspace_id":"ws","user_id":"me","count":2,"highlights":[{"created_at":"2025-01-01T12:00:00Z","quote":"old"},{"created_at":"2026-02-01T12:00:00Z","quote":"new"}]}`)
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_TOKEN", "mat_test-token")
	cmd := newChatHighlightsCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--from", "2026-01-01"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"filtered":true`) || strings.Contains(buf.String(), `"old"`) || !strings.Contains(buf.String(), `"new"`) {
		t.Fatal(buf.String())
	}
}
