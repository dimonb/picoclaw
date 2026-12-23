package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newDownloadTestChannel returns a channel whose getFile calls go to caller and
// whose file downloads are served by a local server answering with "voice-bytes".
func newDownloadTestChannel(t *testing.T, caller *stubCaller) *TelegramChannel {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("voice-bytes"))
	}))
	t.Cleanup(server.Close)

	bot, err := telego.NewBot(testToken,
		telego.WithAPICaller(caller),
		telego.WithAPIServer(server.URL),
		telego.WithDiscardLogger(),
	)
	require.NoError(t, err)

	ch := newTestChannel(t, caller)
	ch.bot = bot
	ch.fileRetryDelay = time.Millisecond
	return ch
}

func getFileOK(t *testing.T) (*ta.Response, error) {
	t.Helper()
	b, err := json.Marshal(&telego.File{FileID: "voice-id", FilePath: "voice/file_1.oga"})
	require.NoError(t, err)
	return &ta.Response{Ok: true, Result: b}, nil
}

func countGetFile(calls []stubCall) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c.URL, "getFile") {
			n++
		}
	}
	return n
}

func collectVoice(ch *TelegramChannel) (telegramMessageParts, []string) {
	var stored []string
	msg := &telego.Message{MessageID: 1, Voice: &telego.Voice{FileID: "voice-id"}}
	parts := ch.collectTelegramMessageParts(context.Background(), msg, 0, 1, func(localPath, _ string) string {
		stored = append(stored, localPath)
		return localPath
	})
	return parts, stored
}

func TestCollectParts_VoiceRetriedAfterConnectionReset(t *testing.T) {
	attempts := 0
	caller := &stubCaller{callFn: func(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("read tcp4: connection reset by peer")
		}
		return getFileOK(t)
	}}
	ch := newDownloadTestChannel(t, caller)

	parts, stored := collectVoice(ch)

	assert.Equal(t, 2, countGetFile(caller.calls))
	assert.Equal(t, []string{"[voice]"}, parts.content)
	require.Len(t, stored, 1)
	t.Cleanup(func() { _ = os.Remove(stored[0]) })
	got, err := os.ReadFile(stored[0])
	require.NoError(t, err)
	assert.Equal(t, "voice-bytes", string(got))
}

func TestCollectParts_VoiceLostIsAnnounced(t *testing.T) {
	caller := &stubCaller{callFn: func(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
		return nil, errors.New("read tcp4: connection reset by peer")
	}}
	ch := newDownloadTestChannel(t, caller)

	parts, stored := collectVoice(ch)

	assert.Equal(t, fileDownloadAttempts, countGetFile(caller.calls))
	assert.Empty(t, stored)
	require.Len(t, parts.content, 1)
	assert.Contains(t, parts.content[0], "voice message not received")
	assert.Contains(t, parts.content[0], "send it again")
}

// The marker must not look like an attached-media placeholder, or the agent
// would expect a file that is not there. The patterns are copies of
// audioAnnotationRe (pkg/channels) and the placeholder regexes in pkg/agent.
var placeholderPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\[(voice|audio)(?::[^\]]*)?\]`),
	regexp.MustCompile(`\[(image|audio|video|file)(:\s+[^\]]*)?\]`),
}

func TestMediaNotReceivedIsNotAPlaceholder(t *testing.T) {
	for _, what := range []string{"voice message", "audio", "file", "photo 1"} {
		marker := mediaNotReceived(what)
		for _, re := range placeholderPatterns {
			assert.False(t, re.MatchString(marker), "%q matches %s", marker, re)
		}
	}
}

func TestDownloadFile_ClientErrorIsNotRetried(t *testing.T) {
	caller := &stubCaller{callFn: func(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
		return &ta.Response{
			Ok:    false,
			Error: &ta.Error{ErrorCode: 400, Description: "Bad Request: file is too big"},
		}, nil
	}}
	ch := newDownloadTestChannel(t, caller)

	assert.Empty(t, ch.downloadFile(context.Background(), "voice-id", ".ogg"))
	assert.Equal(t, 1, countGetFile(caller.calls))
}

func TestDownloadFile_RateLimitIsRetried(t *testing.T) {
	attempts := 0
	caller := &stubCaller{callFn: func(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
		attempts++
		if attempts == 1 {
			return &ta.Response{Ok: false, Error: &ta.Error{ErrorCode: 429, Description: "Too Many Requests"}}, nil
		}
		return getFileOK(t)
	}}
	ch := newDownloadTestChannel(t, caller)

	path := ch.downloadFile(context.Background(), "voice-id", ".ogg")
	require.NotEmpty(t, path)
	t.Cleanup(func() { _ = os.Remove(path) })
	assert.Equal(t, 2, countGetFile(caller.calls))
}
