package channels

import (
	"context"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/sipeed/picoclaw/pkg/bus"
)

// silentTestChannel records what the manager does with a silent reply.
type silentTestChannel struct {
	mockChannel
	mu           sync.Mutex
	deleted      []string
	silentFor    []bus.OutboundMessage
	typing       int
	reactions    int
	placeholders int
}

func (c *silentTestChannel) DeleteMessage(_ context.Context, _, messageID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleted = append(c.deleted, messageID)
	return nil
}

func (c *silentTestChannel) HandleSilentReply(_ context.Context, msg bus.OutboundMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.silentFor = append(c.silentFor, msg)
}

func (c *silentTestChannel) StartTyping(context.Context, string) (func(), error) {
	c.mu.Lock()
	c.typing++
	c.mu.Unlock()
	return func() {}, nil
}

func (c *silentTestChannel) ReactToMessage(context.Context, string, string) (func(), error) {
	c.mu.Lock()
	c.reactions++
	c.mu.Unlock()
	return func() {}, nil
}

// A silent final (NO_REPLY) is never sent: typing stops, the reaction is
// undone, the placeholder deleted and the channel's own handler notified.
func TestRunWorker_SilentReplyCleansUpWithoutSending(t *testing.T) {
	m := newTestManager()
	ch := &silentTestChannel{}
	var typingStopped, reactionUndone bool
	m.RecordTypingStop("test", "chat1", func() { typingStopped = true })
	m.RecordReactionUndo("test", "chat1", func() { reactionUndone = true })
	m.RecordPlaceholder("test", "chat1", "ph-1")

	w := &channelWorker{
		ch:      ch,
		queue:   make(chan bus.OutboundMessage, 1),
		done:    make(chan struct{}),
		limiter: rate.NewLimiter(rate.Inf, 1),
	}
	go m.runWorker(t.Context(), "test", w)

	feedback := make(chan bus.DeliveryResult, 1)
	msg := testOutboundMessage(bus.OutboundMessage{Channel: "test", ChatID: "chat1", Feedback: feedback})
	msg.Context.Raw = map[string]string{"message_kind": bus.MessageKindSilent, "outbound_kind": "final"}
	w.queue <- msg

	select {
	case res := <-feedback:
		if res.Err != nil || len(res.IDs) != 0 {
			t.Fatalf("feedback = %+v, want empty success", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no feedback for silent reply")
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if len(ch.sentMessages) != 0 {
		t.Errorf("silent reply was sent: %+v", ch.sentMessages)
	}
	if !typingStopped || !reactionUndone {
		t.Errorf("typingStopped=%v reactionUndone=%v", typingStopped, reactionUndone)
	}
	if len(ch.deleted) != 1 || ch.deleted[0] != "ph-1" {
		t.Errorf("placeholder deletes = %v", ch.deleted)
	}
	if len(ch.silentFor) != 1 {
		t.Errorf("SilentReplyHandler calls = %d", len(ch.silentFor))
	}
}

func (c *silentTestChannel) SendPlaceholder(context.Context, string) (string, error) {
	c.placeholders++
	return "ph-1", nil
}

func TestHandleInbound_GroupTypingOptIn(t *testing.T) {
	tests := []struct {
		name, chatType        string
		mentioned, optIn      bool
		wantTyping, wantOther int
	}{
		{"direct", "direct", false, false, 1, 1},
		{"mentioned", "group", true, true, 1, 1},
		{"default group", "group", false, false, 0, 0},
		{"opted-in group", "group", false, true, 1, 0},
		{"broadcast channel", "channel", false, true, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgBus := bus.NewMessageBus()
			defer msgBus.Close()
			ch := &silentTestChannel{}
			var opts []BaseChannelOption
			if tt.optIn {
				opts = append(opts, WithUnaddressedGroupTyping())
			}
			ch.BaseChannel = *NewBaseChannel("test", nil, msgBus, nil, opts...)
			ch.SetOwner(ch)
			ch.SetPlaceholderRecorder(newTestManager())
			ch.HandleInboundContext(t.Context(), "chat1", "hi", nil, bus.InboundContext{
				Channel: "test", ChatID: "chat1", ChatType: tt.chatType, SenderID: "u1",
				MessageID: "m1", Mentioned: tt.mentioned,
			})
			<-msgBus.InboundChan()
			if ch.typing != tt.wantTyping || ch.reactions != tt.wantOther || ch.placeholders != tt.wantOther {
				t.Errorf("typing/reactions/placeholders = %d/%d/%d, want %d/%d/%d",
					ch.typing, ch.reactions, ch.placeholders, tt.wantTyping, tt.wantOther, tt.wantOther)
			}
		})
	}
}
