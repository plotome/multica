package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// recordingTitleLLM answers every completion with title and records prompts.
func recordingTitleLLM(t *testing.T, title string) (*httptest.Server, chan string) {
	t.Helper()
	prompts := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n := len(body.Messages); n > 0 {
			prompts <- body.Messages[n-1].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":`+jsonString(title)+`},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, prompts
}

func sessionWithFirstMessage(t *testing.T, title, content string) db.ChatSession {
	t.Helper()
	session := newChatTitleTestSession(t, title)
	if _, err := testPool.Exec(context.Background(),
		`INSERT INTO chat_message (chat_session_id, role, content) VALUES ($1, 'user', $2)`,
		uuidToString(session.ID), content); err != nil {
		t.Fatalf("insert first message: %v", err)
	}
	return session
}

func TestChatTitleReply_ReplacesDerivedTitle(t *testing.T) {
	requireDB(t)
	srv, prompts := recordingTitleLLM(t, "侧边栏标题截断")
	withStubLLM(t, srv)
	session := sessionWithFirstMessage(t, "帮我看下这个", "帮我看下这个")

	_, applied, err := testHandler.refineChatSessionTitle(context.Background(), session, "侧边栏只截了第一句话")
	if err != nil || !applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if got := chatSessionTitleFromDB(t, session.ID); got != "侧边栏标题截断" {
		t.Fatalf("title = %q", got)
	}
	prompt := <-prompts
	if !strings.Contains(prompt, "帮我看下这个") || !strings.Contains(prompt, "侧边栏只截了第一句话") {
		t.Fatalf("prompt must carry message and reply: %q", prompt)
	}
}

func TestChatTitleReply_KeepsManualTitle(t *testing.T) {
	requireDB(t)
	srv, prompts := recordingTitleLLM(t, "Generated")
	withStubLLM(t, srv)
	session := sessionWithFirstMessage(t, "My own name", "take a look at this")

	_, applied, err := testHandler.refineChatSessionTitle(context.Background(), session, "reply")
	if err != nil || applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if len(prompts) != 0 {
		t.Fatal("a manually titled chat must not reach the model")
	}
}

func TestChatTitleReply_RefinesGeneratedTitleOnce(t *testing.T) {
	requireDB(t)
	srv, prompts := recordingTitleLLM(t, "Refined")
	withStubLLM(t, srv)
	session := sessionWithFirstMessage(t, "Early title", "take a look at this")
	key := uuidToString(session.ID)
	testHandler.autoChatTitles.Store(key, "Early title")
	t.Cleanup(func() { testHandler.autoChatTitles.Delete(key) })

	updated, applied, err := testHandler.refineChatSessionTitle(context.Background(), session, "reply")
	if err != nil || !applied || updated.Title != "Refined" {
		t.Fatalf("title=%q applied=%v err=%v", updated.Title, applied, err)
	}
	<-prompts
	if _, applied, err = testHandler.refineChatSessionTitle(context.Background(), updated, "second reply"); err != nil || applied {
		t.Fatalf("second reply: applied=%v err=%v", applied, err)
	}
	if len(prompts) != 0 {
		t.Fatal("a settled title must not reach the model again")
	}
}

// The whole path: a real send and completion, through the TaskService hook.
func TestChatTitleReply_RunsWhenTurnCompletes(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	agentID, sessionID, runtimeID, daemonID := setupDirectChatSession(t, ctx, "take a look at this")
	taskID := sendDirectChat(t, ctx, agentID, sessionID, "take a look at this")
	claimTaskForRuntimeGuard(t, runtimeID, daemonID)
	markTaskRunning(t, ctx, taskID)

	srv, _ := recordingTitleLLM(t, "Fix sidebar titles")
	withStubLLM(t, srv)
	if _, err := testHandler.TaskService.CompleteTask(ctx, parseUUID(taskID), completeResult(t, "The sidebar cuts titles"), "", "", "", false, "", ""); err != nil {
		t.Fatalf("complete task: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := chatSessionTitleFromDB(t, parseUUID(sessionID))
		if got == "Fix sidebar titles" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("title = %q", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
