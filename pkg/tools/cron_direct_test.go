package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/cron"
)

func cronChatContext() context.Context {
	return WithToolContext(context.Background(), "telegram", "chat-1")
}

// addCronJobViaTool adds a job the way the model does and returns what was stored.
func addCronJobViaTool(t *testing.T, tool *CronTool, args map[string]any) cron.CronJob {
	t.Helper()
	args["action"] = "add"
	if result := tool.Execute(cronChatContext(), args); result.IsError {
		t.Fatalf("add failed: %s", result.ForLLM)
	}
	jobs := tool.cronService.ListJobs(true)
	return jobs[len(jobs)-1]
}

func TestCronTool_AddJobWithTimezone(t *testing.T) {
	tool := newTestCronTool(t)
	job := addCronJobViaTool(t, tool, map[string]any{
		"message": "practice", "cron_expr": "30 21 * * *", "tz": "Asia/Jerusalem",
	})
	if job.Schedule.TZ != "Asia/Jerusalem" {
		t.Fatalf("tz = %q", job.Schedule.TZ)
	}
	if job.State.NextRunAtMS == nil {
		t.Fatal("no next run")
	}
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Fatal(err)
	}
	if got := time.UnixMilli(*job.State.NextRunAtMS).In(loc).Format("15:04"); got != "21:30" {
		t.Fatalf("next run at %s Jerusalem time, want 21:30", got)
	}
}

func TestCronTool_AddJobRejectsSchedulesThatNeverFire(t *testing.T) {
	tests := []struct {
		name, want string
		args       map[string]any
	}{
		{"unknown timezone", "IANA", map[string]any{"cron_expr": "0 9 * * *", "tz": "Asia/Jerusalim"}},
		{"CRON_TZ prefix", "valid cron", map[string]any{"cron_expr": "CRON_TZ=Asia/Jerusalem 0 9 * * *"}},
		{"tz not a string", "must be a string", map[string]any{"cron_expr": "0 9 * * *", "tz": 2.0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := newTestCronTool(t)
			tt.args["action"], tt.args["message"] = "add", "practice"
			result := tool.Execute(cronChatContext(), tt.args)
			if !result.IsError || !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("result = %+v, want error containing %q", result, tt.want)
			}
			if n := len(tool.cronService.ListJobs(true)); n != 0 {
				t.Fatalf("%d jobs stored, want none", n)
			}
		})
	}
}

func TestCronTool_UpdateTimezone(t *testing.T) {
	tests := []struct {
		name             string
		args             map[string]any
		wantExpr, wantTZ string
	}{
		{"new hours keep tz", map[string]any{"cron_expr": "0 10 * * *"}, "0 10 * * *", "Asia/Jerusalem"},
		{"empty tz keeps tz", map[string]any{"cron_expr": "0 10 * * *", "tz": ""}, "0 10 * * *", "Asia/Jerusalem"},
		{"tz alone", map[string]any{"tz": "Europe/Moscow"}, "0 9 * * *", "Europe/Moscow"},
		{"both", map[string]any{"cron_expr": "0 10 * * *", "tz": "UTC"}, "0 10 * * *", "UTC"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := newTestCronTool(t)
			job := addCronJobViaTool(t, tool, map[string]any{
				"message": "practice", "cron_expr": "0 9 * * *", "tz": "Asia/Jerusalem",
			})
			tt.args["action"], tt.args["job_id"] = "update", job.ID
			if result := tool.Execute(cronChatContext(), tt.args); result.IsError {
				t.Fatal(result.ForLLM)
			}
			updated, _ := tool.cronService.GetJob(job.ID)
			if updated.Schedule.Expr != tt.wantExpr || updated.Schedule.TZ != tt.wantTZ {
				t.Fatalf("schedule = %+v", updated.Schedule)
			}
			if updated.State.NextRunAtMS == nil {
				t.Fatal("no next run after update")
			}
		})
	}
}

func TestCronTool_UpdateTimezoneNeedsCronExpr(t *testing.T) {
	tool := newTestCronTool(t)
	job := addCronJobViaTool(t, tool, map[string]any{"message": "practice", "every_seconds": 60.0})
	result := tool.Execute(cronChatContext(), map[string]any{"action": "update", "job_id": job.ID, "tz": "UTC"})
	if !result.IsError || !strings.Contains(result.ForLLM, "cron_expr jobs") {
		t.Fatalf("result = %+v", result)
	}
}

func TestCronTool_DirectDeliveryRejectsCommand(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action": "add", "message": "x", "every_seconds": 60.0, "command": "df -h", "deliver": "direct",
	})
	if !result.IsError || !strings.Contains(result.ForLLM, "cannot be combined") {
		t.Fatalf("add result = %+v", result)
	}

	job := addTestCronJob(t, tool, "disk", "cli", "direct", "df -h")
	update := map[string]any{"action": "update", "job_id": job.ID, "deliver": "direct"}
	if result = tool.Execute(ctx, update); !result.IsError {
		t.Fatal("command job accepted direct delivery")
	}
	if saved, _ := tool.cronService.GetJob(job.ID); saved.Payload.Deliver != "" {
		t.Fatalf("rejected update was saved: %+v", saved.Payload)
	}
}

// runDirectJob fires a direct job, answers the delivery with res and returns
// the published message and the outcome of the firing.
func runDirectJob(
	t *testing.T,
	tool *CronTool,
	job *cron.CronJob,
	res bus.DeliveryResult,
) (bus.OutboundMessage, error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := tool.ExecuteJob(context.Background(), job)
		done <- err
	}()
	msg := waitForOutboundMessage(t, tool)
	msg.Feedback <- res
	select {
	case err := <-done:
		return msg, err
	case <-time.After(2 * time.Second):
		t.Fatal("ExecuteJob did not return after delivery feedback")
		return msg, nil
	}
}

func TestCronTool_ExecuteJobDirectPostsMessageWithoutTurn(t *testing.T) {
	tool := newTestCronTool(t)
	job := addCronJobViaTool(t, tool, map[string]any{
		"message": "Time for practice 😊", "cron_expr": "0 9 * * *", "deliver": "direct",
	})
	job.Payload.SessionKey, job.Payload.AgentID = "sk_v1_deadbeef", "main"

	msg, err := runDirectJob(t, tool, &job, bus.DeliveryResult{IDs: []string{"1"}})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "Time for practice 😊" {
		t.Fatalf("content = %q, want the message verbatim", msg.Content)
	}
	if msg.Context.Channel != "telegram" || msg.Context.ChatID != "chat-1" {
		t.Fatalf("target = %+v", msg.Context)
	}
	if msg.SessionKey != "sk_v1_deadbeef" || msg.AgentID != "main" {
		t.Fatalf("delivery not attributed to the session: %+v", msg)
	}
	select {
	case in := <-tool.msgBus.InboundChan():
		t.Fatalf("direct job started an agent turn: %+v", in)
	default:
	}
}

func TestCronTool_ExecuteJobDirectReportsFailedDelivery(t *testing.T) {
	tool := newTestCronTool(t)
	job := addCronJobViaTool(t, tool, map[string]any{
		"message": "practice", "cron_expr": "0 9 * * *", "deliver": "direct",
	})
	sendErr := errors.New("chat not found")
	if _, err := runDirectJob(t, tool, &job, bus.DeliveryResult{Err: sendErr}); !errors.Is(err, sendErr) {
		t.Fatalf("error = %v, want %v", err, sendErr)
	}
}
