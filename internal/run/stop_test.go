package run

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

type gateStream struct {
	frames []runtime.Frame
	i      int
	gate   chan struct{}
}

func (s *gateStream) Next() (runtime.Frame, error) {
	if s.i >= len(s.frames) {
		return runtime.Frame{}, context.Canceled
	}
	frame := s.frames[s.i]
	s.i++
	if frame.Data == "[DONE]" {
		<-s.gate
	}
	return frame, nil
}

func (s *gateStream) Close() error { return nil }

type gateClient struct {
	gate chan struct{}
}

func (c gateClient) Open(_ context.Context, req runtime.Send) (runtime.Stream, error) {
	return &gateStream{
		gate: c.gate,
		frames: []runtime.Frame{
			{Comment: "cast-stream " + req.StreamID},
			{Data: `{"jsonrpc":"2.0","result":{"parts":[{"kind":"text","text":"Half"}]}}`, DataEvent: true},
			{Data: "[DONE]", DataEvent: true},
		},
	}, nil
}

func TestStopMarkKeepsFinishFromStoringDone(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), store.Options{Argon: auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	hash, err := auth.Hash("right-password-1", st.Argon())
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, store.NewUser{Email: "stop-mark@example.com", DisplayName: "Ada", Workspace: "Personal", PasswordHash: hash, TOTPSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	sec, err := st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := st.CreateAgent(ctx, user.ID, store.AgentInput{SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := st.CreateRun(ctx, user.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	runner := New(context.Background(), st, gateClient{gate: gate})
	runner.Start(Job{UserID: user.ID, ThreadID: thread.ID, AgentID: agent.ID, RunID: runRow.ID, Text: "hello"})
	deadline := time.Now().Add(2 * time.Second)
	for {
		row, err := st.GetRun(ctx, user.ID, runRow.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "streaming" && row.StreamOffset > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run did not stream: %s offset %d", row.Status, row.StreamOffset)
		}
		time.Sleep(5 * time.Millisecond)
	}
	runner.MarkStop(runRow.ID)
	close(gate)
	time.Sleep(40 * time.Millisecond)
	row, err := st.GetRun(ctx, user.ID, runRow.ID)
	if err != nil || row.Status != "streaming" {
		t.Fatalf("pending status %s %v", row.Status, err)
	}
	runner.CommitStop(runRow.ID)
	time.Sleep(40 * time.Millisecond)
	row, err = st.GetRun(ctx, user.ID, runRow.ID)
	if err != nil || row.Status != "streaming" {
		t.Fatalf("committed status %s %v", row.Status, err)
	}
	stopped, text, changed, err := st.StopRun(ctx, user.ID, runRow.ID, true)
	if err != nil || !changed || stopped.Status != "stopped" || text != "Half" {
		t.Fatalf("stop %+v %q %v %v", stopped, text, changed, err)
	}
}
