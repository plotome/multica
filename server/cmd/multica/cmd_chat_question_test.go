package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestChatQuestionRequiresReceipt(t *testing.T) {
	const id = "bb886015-edb7-41ec-8cd4-cf6a016ef649"
	for _, r := range []chatQuestionReceipt{{}, {Session: id}, {Message: id}, {Session: id, Message: "accepted"}} {
		if r.valid() {
			t.Fatal("incomplete receipt", r)
		}
	}
	if !(chatQuestionReceipt{Session: id, Message: id}).valid() {
		t.Fatal("missing valid receipt")
	}
}

func TestChatQuestionAcceptedIsNotAReceipt(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("q.json", []byte(questionFileJSON), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/chat/questions" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	cmd := newIssueQuestionAskTestCmd()
	_ = cmd.Flags().Set("file", "q.json")
	var out, errs bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errs)
	if runChatQuestionAsk(cmd, nil) == nil || out.Len() != 0 {
		t.Fatalf("false receipt %s", out.String())
	}
	for _, text := range []string{"Which orders", "Current filter", "All orders"} {
		if !strings.Contains(errs.String(), text) {
			t.Fatalf("missing fallback: %s", errs.String())
		}
	}
}
