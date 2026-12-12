package web

import (
	"context"
	"testing"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/run"
)

type racingCancelHost struct {
	*host.Fake
	onCancel func()
}

func (r *racingCancelHost) Cancel(ctx context.Context, endpoint, token, runID string) error {
	if r.onCancel != nil {
		r.onCancel()
	}
	return nil
}

func TestChatToolStopOneBlocksConcurrentFinish(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner, _ := h.account("stopone-owner@example.com", "Alex Stop", "correct-horse-1")
	bot := seedCaller(t, h, owner, "StopBot")
	dm, err := h.st.DMThread(ctx, owner.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.BeginVM(ctx, owner.ID, bot.ID, host.MachineName(bot.Name, bot.ID), "example.invalid/castbot-runtime:s07"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, owner.ID, bot.ID, "vm-stop", "https://stop.microvm.ondigitalocean.com", "running", ""); err != nil {
		t.Fatal(err)
	}
	plain, err := h.st.IssueBootstrap(ctx, owner.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := h.st.ExchangeBootstrap(ctx, bot.ID, plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveVMToken(ctx, bot.ID, tok); err != nil {
		t.Fatal(err)
	}

	runRow, err := h.st.CreateRun(ctx, owner.ID, dm.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}
	runRow.Status = "streaming"

	// Simulate the guest stream goroutine racing to call Runner.Finish while cancelGuest is in flight.
	fake := host.NewFake()
	finishDone := make(chan struct{})
	raceHost := &racingCancelHost{
		Fake: fake,
		onCancel: func() {
			go func() {
				defer close(finishDone)
				_ = h.srv.runs.Finish(run.Job{UserID: owner.ID, ThreadID: dm.ID, AgentID: bot.ID, RunID: runRow.ID}, "raced reply", 0)
			}()
		},
	}
	h.srv.SetHost(raceHost, "example.invalid/castbot-runtime:s07", "https://castbot.example")

	msg, failed := h.srv.stopOne(ctx, owner, runRow)
	<-finishDone
	if failed || msg != chatStopped {
		t.Fatalf("stopOne = (%q, %v), want (%q, false)", msg, failed, chatStopped)
	}
	got, err := h.st.GetRun(ctx, owner.ID, runRow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "stopped" {
		t.Fatalf("run status = %q, want stopped (Runner.Finish raced ahead of StopRun)", got.Status)
	}
}
