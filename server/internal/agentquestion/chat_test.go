package agentquestion

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChatQuestionMasksAgentCredentials(t *testing.T) {
	body := strings.Repeat("abcdef0123", 4)
	token := "mat_" + body
	p := Payload{Text: token, Questions: []Question{{ID: "format", Title: token, Options: []Option{{ID: "a", Label: token}}}}}
	if !RedactChatQuestion(&p) {
		t.Fatal("rejected safe IDs")
	}
	data, _ := json.Marshal(p)
	if strings.Contains(string(data), body) || strings.Contains(RenderQuestion(p), body) {
		t.Fatal("question contains unmasked content")
	}
	p.Questions[0].Options[0].ID = token
	if RedactChatQuestion(&p) {
		t.Fatal("credential used as an option ID")
	}
}
