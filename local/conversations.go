package local

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/embeddedci-com/benchpod-desktop/agent"
	"github.com/embeddedci-com/benchpod-desktop/chat"
)

// The chat history: every conversation is a file in <data>/conversations, kept until the user
// deletes it. The one in the chat is saved after each run; "New chat" (the chat's reset) starts
// another one with the next message; opening one from the list loads it into the chat, where it
// continues. The web app's AI HIL tab has the same API (embeddedci-server internal/aitab).

// maxConversationBytes caps one saved conversation: the oldest tool results (captures) go first,
// then the transcript stays whole.
const maxConversationBytes = 2 << 20

type conversation struct {
	ID        string                     `json:"id"`
	Title     string                     `json:"title"`
	TitleSet  bool                       `json:"title_set,omitempty"` // renamed by the user: kept
	Pod       string                     `json:"pod,omitempty"`       // the pod's connection when it started
	CreatedAt time.Time                  `json:"created_at"`
	UpdatedAt time.Time                  `json:"updated_at"`
	Messages  []agent.Message            `json:"messages"`
	Results   map[string]json.RawMessage `json:"results,omitempty"`
}

// conversationSummary is a row of the list.
type conversationSummary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	PodName   string    `json:"pod_name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type conversationStore struct {
	dir     string
	mu      sync.Mutex
	current string // the conversation in the chat ("" = a new one, saved on its first run)
}

var conversationID = regexp.MustCompile(`^[0-9a-f]{16,32}$`)

func newConversationID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *conversationStore) path(id string) string { return filepath.Join(c.dir, id+".json") }

func (c *conversationStore) load(id string) (*conversation, error) {
	if !conversationID.MatchString(id) {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(c.path(id))
	if err != nil {
		return nil, err
	}
	var conv conversation
	if err := json.Unmarshal(b, &conv); err != nil {
		return nil, err
	}
	return &conv, nil
}

func (c *conversationStore) write(conv *conversation) error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	b, err := encodeConversation(conv)
	if err != nil {
		return err
	}
	tmp := c.path(conv.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path(conv.ID))
}

// encodeConversation drops the oldest results until the file fits maxConversationBytes.
func encodeConversation(conv *conversation) ([]byte, error) {
	b, err := json.Marshal(conv)
	if err != nil || len(b) <= maxConversationBytes || len(conv.Results) == 0 {
		return b, err
	}
	var order []string
	for _, m := range conv.Messages {
		for _, tc := range m.ToolCalls {
			if _, ok := conv.Results[tc.ID]; ok {
				order = append(order, tc.ID)
			}
		}
	}
	trimmed := *conv
	trimmed.Results = make(map[string]json.RawMessage, len(conv.Results))
	for _, id := range order {
		trimmed.Results[id] = conv.Results[id]
	}
	for _, id := range order {
		if b, err = json.Marshal(&trimmed); err != nil || len(b) <= maxConversationBytes {
			return b, err
		}
		delete(trimmed.Results, id)
	}
	return json.Marshal(&trimmed)
}

// save stores the chat's conversation after a run. A history that holds only this run is a new
// conversation (the chat was reset, or it is the first one).
func (c *conversationStore) save(history []agent.Message, added int, results map[string]json.RawMessage, pod string) {
	if len(history) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	var conv *conversation
	if c.current != "" && len(history) > added {
		conv, _ = c.load(c.current)
	}
	if conv == nil {
		conv = &conversation{ID: newConversationID(), CreatedAt: now, Pod: pod}
		c.current = conv.ID
	}
	conv.Messages, conv.Results, conv.UpdatedAt = history, results, now
	if !conv.TitleSet {
		conv.Title = chat.Title(history)
	}
	_ = c.write(conv)
}

func (c *conversationStore) list() []conversationSummary {
	entries, _ := os.ReadDir(c.dir)
	out := []conversationSummary{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		conv, err := c.load(id)
		if err != nil {
			continue
		}
		out = append(out, conversationSummary{ID: conv.ID, Title: conv.Title, PodName: conv.Pod, CreatedAt: conv.CreatedAt, UpdatedAt: conv.UpdatedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// migrateConversation turns the single conversation.json of earlier versions into the first
// conversation of the history, the one in the chat.
func (a *App) migrateConversation() []agent.Message {
	b, err := os.ReadFile(a.conversationPath())
	if err != nil {
		return nil
	}
	var history []agent.Message
	_ = json.Unmarshal(b, &history)
	if len(history) > 0 {
		a.conversations.save(history, 0, nil, "")
	}
	_ = os.Remove(a.conversationPath())
	return history
}

func (a *App) conversationPath() string { return filepath.Join(a.store.Dir(), "conversation.json") }

// saveConversation is the session's OnRun.
func (a *App) saveConversation(added int) {
	msgs, _ := a.session.History()
	a.mu.Lock()
	pod := a.pod.Connection
	a.mu.Unlock()
	a.conversations.save(msgs, added, a.session.Results(), pod)
}

// GET /api/conversations: newest first, with the one in the chat.
func (a *App) serveConversations(w http.ResponseWriter, r *http.Request) {
	a.conversations.mu.Lock()
	cur := a.conversations.current
	a.conversations.mu.Unlock()
	chat.WriteJSON(w, http.StatusOK, map[string]any{"conversations": a.conversations.list(), "current": cur})
}

// POST /api/conversations/{id}/open: the conversation continues in the chat.
func (a *App) serveOpenConversation(w http.ResponseWriter, r *http.Request) {
	c := &a.conversations
	c.mu.Lock()
	defer c.mu.Unlock()
	conv, err := c.load(r.PathValue("id"))
	if err != nil {
		http.Error(w, "no such conversation", http.StatusNotFound)
		return
	}
	if err := a.session.Load(conv.Messages, conv.Results); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	c.current = conv.ID
	w.WriteHeader(http.StatusNoContent)
}

// PATCH /api/conversations/{id} {"title"}.
func (a *App) serveRenameConversation(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		http.Error(w, `send {"title": "..."}`, http.StatusBadRequest)
		return
	}
	title := strings.Join(strings.Fields(body.Title), " ")
	if title == "" || len([]rune(title)) > 200 {
		http.Error(w, "the title is 1 to 200 characters", http.StatusBadRequest)
		return
	}
	c := &a.conversations
	c.mu.Lock()
	defer c.mu.Unlock()
	conv, err := c.load(r.PathValue("id"))
	if err != nil {
		http.Error(w, "no such conversation", http.StatusNotFound)
		return
	}
	conv.Title, conv.TitleSet = title, true
	if err := c.write(conv); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/conversations/{id}. Deleting the one in the chat clears the chat.
func (a *App) serveDeleteConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c := &a.conversations
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.load(id); err != nil {
		http.Error(w, "no such conversation", http.StatusNotFound)
		return
	}
	if id == c.current {
		if err := a.session.Reset(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		c.current = ""
	}
	if err := os.Remove(c.path(id)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
