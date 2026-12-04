package scenario

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var scenarioFunc = regexp.MustCompile(`(?m)^func TestS(\d\d)_`)

// TestScenarioCoverage fails unless every design §8.9 scenario 01-34 has a
// TestSNN_ test and no TestSNN_ file contains t.Skip.
func TestScenarioCoverage(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	var skipped []string
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		ms := scenarioFunc.FindAllStringSubmatch(string(src), -1)
		if len(ms) == 0 {
			continue
		}
		for _, m := range ms {
			have[m[1]] = true
		}
		if strings.Contains(string(src), "t.Skip") {
			skipped = append(skipped, f)
		}
	}
	var missing []string
	for n := 1; n <= 34; n++ {
		if k := fmt.Sprintf("%02d", n); !have[k] {
			missing = append(missing, "S"+k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("scenarios without a test: %s", strings.Join(missing, ", "))
	}
	if len(skipped) > 0 {
		t.Errorf("scenario files with t.Skip: %s", strings.Join(skipped, ", "))
	}
	t.Logf("scenario coverage: %d of 34", 34-len(missing))
}
