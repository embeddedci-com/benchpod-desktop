package local

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/embeddedci-com/benchpod-desktop/agent"
)

func convApp(t *testing.T) (*App, string) {
	t.Helper()
	data := t.TempDir()
	app, err := NewApp(data, "test", "/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	return app, data
}

func listConversations(t *testing.T, h http.Handler) (out struct {
	Conversations []conversationSummary `json:"conversations"`
	Current       string                `json:"current"`
}) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/conversations", nil))
	if rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestConversationHistory(t *testing.T) {
	app, _ := convApp(t)
	h := app.Handler()
	user := func(s string) agent.Message { return agent.Message{Role: agent.RoleUser, Content: s} }
	reply := func(s string) agent.Message { return agent.Message{Role: agent.RoleAssistant, Content: s} }

	// A first run starts a conversation, a second one continues it.
	_ = app.session.Load([]agent.Message{user("power cycle the board"), reply("done")}, nil)
	app.saveConversation(2)
	_ = app.session.Load([]agent.Message{user("power cycle the board"), reply("done"), user("again"), reply("ok")}, nil)
	app.saveConversation(2)
	l := listConversations(t, h)
	if len(l.Conversations) != 1 || l.Conversations[0].Title != "power cycle the board" || l.Current != l.Conversations[0].ID {
		t.Fatalf("after two runs: %+v", l)
	}
	first := l.Current

	// New chat: the next run is another conversation.
	if rec := do(h, "POST", "/api/chat/reset", ""); rec.Code >= 300 {
		t.Fatalf("reset: %d", rec.Code)
	}
	_ = app.session.Load([]agent.Message{user("read the uart"), reply("hello")}, nil)
	app.saveConversation(2)
	l = listConversations(t, h)
	if len(l.Conversations) != 2 || l.Current == first || l.Conversations[0].Title != "read the uart" {
		t.Fatalf("after new chat: %+v", l)
	}

	// Open the first one: it is in the chat again.
	if rec := do(h, "POST", "/api/conversations/"+first+"/open", ""); rec.Code != 204 {
		t.Fatalf("open: %d %s", rec.Code, rec.Body)
	}
	if msgs, _ := app.session.History(); len(msgs) != 4 || msgs[2].Content != "again" {
		t.Fatalf("opened history: %+v", msgs)
	}
	if l = listConversations(t, h); l.Current != first {
		t.Fatalf("current after open: %q", l.Current)
	}

	// Rename sticks across runs.
	if rec := do(h, "PATCH", "/api/conversations/"+first, `{"title":"  Boot  check "}`); rec.Code != 204 {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	_ = app.session.Load([]agent.Message{user("power cycle the board"), reply("done"), user("again"), reply("ok"), user("x"), reply("y")}, nil)
	app.saveConversation(2)
	for _, c := range listConversations(t, h).Conversations {
		if c.ID == first && c.Title != "Boot check" {
			t.Fatalf("renamed title: %q", c.Title)
		}
	}

	// Deleting the open conversation clears the chat.
	if rec := do(h, "DELETE", "/api/conversations/"+first, ""); rec.Code != 204 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if msgs, _ := app.session.History(); len(msgs) != 0 {
		t.Fatalf("chat after deleting the open one: %+v", msgs)
	}
	if l = listConversations(t, h); len(l.Conversations) != 1 || l.Current != "" {
		t.Fatalf("after delete: %+v", l)
	}
	if rec := do(h, "POST", "/api/conversations/../../etc/open", ""); rec.Code == 204 {
		t.Fatal("a bad id opened")
	}
}

func TestConversationMigratesTheOldFile(t *testing.T) {
	data := t.TempDir()
	old, _ := json.Marshal([]agent.Message{{Role: agent.RoleUser, Content: "from 0.2"}})
	if err := os.WriteFile(filepath.Join(data, "conversation.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(data, "test", "/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	l := listConversations(t, app.Handler())
	if len(l.Conversations) != 1 || l.Conversations[0].Title != "from 0.2" || l.Current != l.Conversations[0].ID {
		t.Fatalf("migrated: %+v", l)
	}
	if msgs, _ := app.session.History(); len(msgs) != 1 {
		t.Fatalf("chat after migration: %+v", msgs)
	}
	if _, err := os.Stat(filepath.Join(data, "conversation.json")); !os.IsNotExist(err) {
		t.Fatal("the old file is still there")
	}
}

func TestConversationCapDropsOldestResults(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("x", 900<<10) + `"`)
	conv := &conversation{ID: "abcdefabcdefabcdef", Messages: []agent.Message{
		{Role: agent.RoleAssistant, ToolCalls: []agent.ToolCall{{ID: "a"}}},
		{Role: agent.RoleAssistant, ToolCalls: []agent.ToolCall{{ID: "b"}}},
		{Role: agent.RoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c"}}},
	}, Results: map[string]json.RawMessage{"a": big, "b": big, "c": big}}
	b, err := encodeConversation(conv)
	if err != nil {
		t.Fatal(err)
	}
	var got conversation
	_ = json.Unmarshal(b, &got)
	if len(b) > maxConversationBytes || got.Results["a"] != nil || got.Results["c"] == nil || len(got.Messages) != 3 {
		t.Fatalf("%d bytes, results %d", len(b), len(got.Results))
	}
}
