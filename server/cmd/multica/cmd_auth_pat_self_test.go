package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func TestPATSelfCLI(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	clearDaemonEnvSignals(t)
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"MULTICA_TOKEN", "MULTICA_SERVER_URL", "MULTICA_WORKSPACE_ID"} {
		t.Setenv(name, "")
	}
	t.Setenv("MULTICA_DEBUG", "1")
	const token = "mul_synthetic_only"
	ws, user, id := uuid.NewString(), uuid.NewString(), uuid.NewString()
	want := map[string]string{"workspace_id": ws, "user_id": user, "token_id": id}
	cmd, _, err := rootCmd.Find([]string{"auth", "pat-self"})
	if err != nil || cmd.Name() != "pat-self" {
		t.Fatal("missing command")
	}
	for _, tc := range []struct {
		name, override, task string
		args                 []string
		status               int
		success              bool
	}{
		{name: "named profile", status: 200, success: true},
		{name: "upstream error", status: 403},
		{name: "redirect", status: 302},
		{name: "redirect without location", status: 302},
		{name: "wrong workspace", status: 200},
		{name: "invalid token id", status: 200},
		{name: "login", override: "session"},
		{name: "task token", override: "mat_synthetic"},
		{name: "managed task", task: "test"},
		{name: "target supplied", args: []string{token}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_TASK_ID", tc.task)
			t.Setenv("MULTICA_TOKEN", tc.override)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.RequestURI() != "/api/me/pat" || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Workspace-ID") != ws {
					t.Error("unexpected PAT request")
				}
				out := map[string]string{"token_id": id, "user_id": user, "workspace_id": ws, "secret": token, "error": token}
				switch tc.name {
				case "wrong workspace":
					out["workspace_id"] = uuid.NewString()
				case "invalid token id":
					out["token_id"] = token
				case "redirect":
					w.Header().Set("Location", "/unexpected")
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(out)
			}))
			defer srv.Close()
			if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{ServerURL: srv.URL, Token: token, WorkspaceID: ws}, "fixture"); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			local := &cobra.Command{}
			local.Flags().String("profile", "fixture", "")
			local.SetOut(&buf)
			err := cmd.RunE(local, tc.args)
			if tc.status == 0 && calls.Load() != 0 || tc.status != 0 && calls.Load() != 1 {
				t.Fatal("unexpected network activity")
			}
			if !tc.success {
				if err == nil || buf.Len() != 0 || strings.Contains(cli.FormatError(err, true), token) {
					t.Fatal("did not fail safely")
				}
				return
			}
			var got map[string]string
			if err != nil || json.Unmarshal(buf.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("expected just the three IDs")
			}
		})
	}
}
