package engine_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

type recObserver struct {
	mu   sync.Mutex
	seen [][2]string
}

func (o *recObserver) StepOutcome(step, outcome string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen = append(o.seen, [2]string{step, outcome})
}

type fnAction func(*model.Run) model.Outcome

func (f fnAction) Run(_ context.Context, r *model.Run, _ json.RawMessage) model.Outcome { return f(r) }

func work(t *testing.T, f *fixture, obs engine.StepObserver, act engine.Action) {
	t.Helper()
	w := engine.NewStepWorker[engine.GreetingArgs](f.pool, f.clk, func(model.Step) engine.Action { return act }, engine.WithObserver(obs))
	job := &river.Job[engine.GreetingArgs]{JobRow: &rivertype.JobRow{}, Args: engine.GreetingArgs{StepArgs: engine.StepArgs{RunID: f.run.ID, Attempt: 1}}}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
}

// An applied outcome is reported once, with the step and outcome kind.
func TestStepWorker_ReportsAppliedOutcomeOnce(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	obs := &recObserver{}
	work(t, f, obs, fnAction(func(*model.Run) model.Outcome { return model.Outcome{Kind: "Next"} }))
	if len(obs.seen) != 1 || obs.seen[0] != [2]string{"greeting", "Next"} {
		t.Fatalf("observed %v, want exactly [greeting Next]", obs.seen)
	}
}

// A result that arrives after something else moved the run (T4b finds it no
// longer Calling) changes nothing and is not reported.
func TestStepWorker_LateResultNotReported(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	obs := &recObserver{}
	work(t, f, obs, fnAction(func(r *model.Run) model.Outcome {
		if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET state = 'Failed' WHERE id = $1`, r.ID); err != nil {
			t.Error(err)
		}
		return model.Outcome{Kind: "Next"}
	}))
	if len(obs.seen) != 0 {
		t.Fatalf("observed %v for a late result, want none", obs.seen)
	}
}
