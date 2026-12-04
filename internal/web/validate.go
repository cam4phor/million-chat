package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// Publish validation (design §4.1 item 6, R21).

const (
	maxSteps        = 4
	maxKeywordChars = 30
	stepOrderHelp   = "steps go public reply, greeting, follow gate, link"
)

// stepOrder is the position each step kind may take; stepLabel is how its
// messages name it.
var (
	stepOrder = map[string]int{"public_reply": 0, "greeting": 1, "follow_gate": 2, "link": 3}
	stepLabel = map[string]string{"public_reply": "public reply", "greeting": "greeting", "follow_gate": "follow gate", "link": "link"}
)

// validateDraft is the publish check (R21). It returns every problem, not the
// first: workflow-level count, a missing greeting or link, then each step in
// order, then the keywords.
func validateDraft(steps []model.StepSpec, keywords []string, dmKeyword string) []StepProblem {
	var ps []StepProblem
	add := func(step, msg string) { ps = append(ps, StepProblem{step, msg}) }
	set := actions.New(nil)

	if len(steps) > maxSteps {
		add("", fmt.Sprintf("a workflow has at most %d steps", maxSteps))
	}
	has := map[string]bool{}
	for _, s := range steps {
		has[s.Kind] = true
	}
	if !has["greeting"] {
		add("greeting", "add a greeting")
	}
	if !has["link"] {
		add("link", "add a link")
	}
	prev := -1
	for _, s := range steps {
		act, ok := set.ForKind(s.Kind)
		if !ok {
			add(s.Kind, "unknown step type")
			continue
		}
		switch pos := stepOrder[s.Kind]; {
		case pos == prev:
			add(s.Kind, fmt.Sprintf("only one %s is allowed", stepLabel[s.Kind]))
		case pos < prev:
			add(s.Kind, fmt.Sprintf("%s is out of order: %s", stepLabel[s.Kind], stepOrderHelp))
		default:
			prev = pos
		}
		if err := act.Validate(s.Config); err != nil {
			add(s.Kind, err.Error())
		}
		var o struct {
			Retries *int `json:"retries"`
			MaxAsks *int    `json:"max_asks"`
			IfNot   *string `json:"if_not_following"`
		}
		if json.Unmarshal(s.Config, &o) == nil {
			if o.Retries != nil && (*o.Retries < 0 || *o.Retries > engine.MaxStepRetries) {
				add(s.Kind, fmt.Sprintf("retries is 0 to %d", engine.MaxStepRetries))
			}
			if o.MaxAsks != nil && s.Kind == "follow_gate" && (*o.MaxAsks < 1 || *o.MaxAsks > engine.MaxFollowAsks) {
				add(s.Kind, fmt.Sprintf("times to ask is 1 to %d", engine.MaxFollowAsks))
			}
			if o.IfNot != nil && s.Kind == "follow_gate" && *o.IfNot != engine.IfNotFollowingStop && *o.IfNot != engine.IfNotFollowingContinue {
				add(s.Kind, `if they don't follow must be "stop" or "continue"`)
			}
		}
	}

	emptyKeyword := false
	for _, k := range keywords {
		switch {
		case k == "":
			emptyKeyword = true
		case strings.ContainsFunc(k, unicode.IsSpace):
			add("keywords", fmt.Sprintf("keyword %q can't contain spaces", k))
		case utf8.RuneCountInString(k) > maxKeywordChars:
			add("keywords", fmt.Sprintf("keyword %q is at most %d characters", k, maxKeywordChars))
		}
	}
	if emptyKeyword {
		add("keywords", "keywords can't be empty")
	}
	if strings.ContainsFunc(dmKeyword, unicode.IsSpace) {
		add("dm_keyword", "DM keyword must be a single word")
	}
	return ps
}
