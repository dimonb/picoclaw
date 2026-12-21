package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestCodexWSChainedAssistantOutput(t *testing.T) {
	for _, tt := range []struct {
		name          string
		tool, rewrite bool
		previous      string
		want          []string
	}{
		{"tool result only", true, false, "resp_1", []string{"function_call_output:"}},
		{"next user message only", false, false, "resp_1", []string{"message:user"}},
		{"rewritten output replays full history", true, true, "prewarm", []string{"message:user", "message:assistant", "function_call:", "function_call_output:"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkCodexWSChainedAssistantOutput(t, tt.tool, tt.rewrite, tt.previous, tt.want)
		})
	}
}

func checkCodexWSChainedAssistantOutput(t *testing.T, tool, rewrite bool, previous string, want []string) {
	t.Helper()
	type wire struct {
		Generate *bool  `json:"generate"`
		Previous string `json:"previous_response_id"`
		Input    []struct {
			Type string `json:"type"`
			Role string `json:"role"`
		} `json:"input"`
	}
	reqs := make(chan wire, 4)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := upgrader.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		for {
			_, data, e := c.ReadMessage()
			if e != nil {
				return
			}
			var req wire
			if json.Unmarshal(data, &req) != nil {
				return
			}
			if req.Generate != nil && !*req.Generate {
				if c.WriteMessage(
					websocket.TextMessage,
					[]byte(`{"type":"response.completed","response":{"id":"prewarm"}}`),
				) != nil {
					return
				}
				continue
			}
			reqs <- req
			events := []string{
				`{"type":"response.output_item.done","item":{"id":"m1","type":"message","content":[{"type":"output_text","text":"probe"}]}}`,
			}
			if tool {
				events = append(
					events,
					`{"type":"response.output_item.done","item":{"id":"f1","type":"function_call","call_id":"call_1","name":"probe","arguments":"{}"}}`,
				)
			}
			events = append(events, `{"type":"response.completed","response":{"id":"resp_1"}}`)
			for _, ev := range events {
				if c.WriteMessage(websocket.TextMessage, []byte(ev)) != nil {
					return
				}
			}
		}
	}))
	defer srv.Close()
	p := &CodexWSProvider{
		tokenSource:     func() (string, string, error) { return "synthetic", "", nil },
		baseURL:         "ws" + strings.TrimPrefix(srv.URL, "http"),
		sessions:        make(map[string]*wsSessionState),
		done:            make(chan struct{}),
		effortFallbacks: make(map[string]string),
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opts := map[string]any{"session_key": "synthetic"}
	msgs := []Message{{Role: "user", Content: "test"}}
	resp, e := p.Chat(ctx, msgs, nil, "gpt-5.5", opts)
	if e != nil {
		t.Fatal(e)
	}
	assistant := Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls}
	if rewrite {
		assistant.Content = "rewritten"
	}
	msgs = append(msgs, assistant)
	if tool {
		if len(resp.ToolCalls) != 1 {
			t.Fatal("missing synthetic call")
		}
		msgs = append(msgs, Message{Role: "tool", ToolCallID: resp.ToolCalls[0].ID, Content: "result"})
	} else {
		msgs = append(msgs, Message{Role: "user", Content: "next"})
	}
	if _, e = p.Chat(ctx, msgs, nil, "gpt-5.5", opts); e != nil {
		t.Fatal(e)
	}
	<-reqs
	got := <-reqs
	items := make([]string, 0, len(got.Input))
	for _, item := range got.Input {
		items = append(items, item.Type+":"+item.Role)
	}
	if got.Previous != previous || !slices.Equal(items, want) {
		t.Fatalf("previous=%q input=%v; want previous=%q input=%v", got.Previous, items, previous, want)
	}
}
