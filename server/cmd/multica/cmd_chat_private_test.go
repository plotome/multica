package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrivateChatCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	const since = "2025-01-01T00:00:00+08:00"
	const until = "2025-01-01T00:01:00+08:00"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/private/wake":
			var m map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil || len(m) != 1 || m["key"] != "one" {
				t.Error("unexpected wake")
			}
		case "/api/chat/private/source":
			q := r.URL.Query()
			if r.Method != "GET" || len(q) != 2 || q.Get("since") != since || q.Get("until") != until {
				t.Error("invalid window")
			}
		case "/api/chat/private/identity":
			if r.Method != "GET" || r.URL.RawQuery != "" {
				t.Error("invalid identity request")
			}
		default:
			t.Error("unexpected path")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "test")
	t.Setenv("MULTICA_TOKEN", "mat_synthetic")
	for _, args := range [][]string{{"wake", "--key", "one"}, {"source", "--since", since, "--until", until}, {"identity"}} {
		cmd, _, err := chatCmd.Find([]string{"private", args[0]})
		if err != nil || cmd.Name() != args[0] {
			t.Fatal("missing command", err)
		}
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ParseFlags(args[1:]); err != nil {
			t.Fatal(err)
		}
		if err := cmd.RunE(cmd, nil); err != nil {
			t.Fatal(err)
		}
		var result map[string]bool
		if json.Unmarshal(out.Bytes(), &result) != nil || !result["ok"] {
			t.Fatal("invalid output")
		}
	}
}
