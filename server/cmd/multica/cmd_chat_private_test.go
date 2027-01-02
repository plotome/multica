package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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

func TestPrivateReviewCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	const root = "00000000-0000-4000-8000-000000000001"
	var old atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]string
		if r.Method != "POST" || r.URL.Path != "/api/chat/private/wake" || json.NewDecoder(r.Body).Decode(&m) != nil || len(m) != 2 || m["key"] != "digest" || m["resume_after"] != root {
			t.Error("invalid review request")
		}
		if old.Load() {
			_, _ = w.Write([]byte(`{"task_id":"original","replayed":true}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"review_of": root, "task_id": "next", "session_id": "same", "replayed": true})
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "test")
	t.Setenv("MULTICA_TOKEN", "mul_synthetic")
	cmd, _, err := chatCmd.Find([]string{"private", "wake"})
	if err != nil {
		t.Fatal(err)
	}
	before := cmd.OutOrStdout()
	defer cmd.SetOut(before)
	for _, name := range []string{"key", "resume-after"} {
		flag := cmd.Flags().Lookup(name)
		changed, value := flag.Changed, flag.Value.String()
		defer func() { flag.Changed = changed; _ = flag.Value.Set(value) }()
	}
	var out bytes.Buffer
	cmd.SetOut(&out)
	for _, id := range []string{"", "bad", root, root} {
		out.Reset()
		if err := cmd.ParseFlags([]string{"--key", "digest", "--resume-after", id}); err != nil {
			t.Fatal(err)
		}
		err := cmd.RunE(cmd, nil)
		if id != root || old.Load() {
			if err == nil || out.Len() != 0 {
				t.Fatal("accepted invalid or legacy review")
			}
			continue
		}
		var got map[string]any
		if err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got["review_of"] != root || got["replayed"] != true {
			t.Fatal("missing continuation receipt", err)
		}
		old.Store(true)
	}
}

func TestPrivateRepairCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	const root = "00000000-0000-4000-8000-000000000001"
	const review = "00000000-0000-4000-8000-000000000002"
	const repair = "00000000-0000-4000-8000-000000000003"
	var legacy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args map[string]string
		if r.Header.Get("X-Private-Review") != "private-repair-v2" || json.NewDecoder(r.Body).Decode(&args) != nil || len(args) != 3 || args["key"] != "k" || args["resume_after"] != root || args["repair_after"] != review {
			t.Error("invalid request")
		}
		if legacy.Load() {
			json.NewEncoder(w).Encode(map[string]any{"task_id": review, "review_of": root})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"session_id": root, "task_id": repair, "review_of": root, "repair_of": review, "replayed": true})
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "test")
	t.Setenv("MULTICA_TOKEN", "mul_synthetic")
	cmd, _, err := chatCmd.Find([]string{"private", "wake"})
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.SetOut(cmd.OutOrStdout())
	for _, name := range []string{"key", "resume-after", "repair-after"} {
		flag := cmd.Flags().Lookup(name)
		changed, value := flag.Changed, flag.Value.String()
		defer func() { flag.Changed = changed; _ = flag.Value.Set(value) }()
	}
	for _, id := range []string{"", "bad", root, review, review} {
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ParseFlags([]string{"--key", "k", "--resume-after", root, "--repair-after", id}); err != nil {
			t.Fatal(err)
		}
		err := cmd.RunE(cmd, nil)
		if id != review || legacy.Load() {
			if err == nil || out.Len() != 0 {
				t.Fatal("accepted invalid or downgraded receipt")
			}
		} else if err != nil || !bytes.Contains(out.Bytes(), []byte(repair)) {
			t.Fatal("missing repair", err)
		}
		if id == review {
			legacy.Store(true)
		}
	}
}
