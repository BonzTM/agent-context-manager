package recalleval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	// The test runs acm as a process. This import makes the test cache notice a
	// change of the program.
	_ "github.com/bonztm/agent-context-manager/internal/cli"
	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

const (
	buildTimeout = 5 * time.Minute
	maxParallel  = 8
	baselineFile = "testdata/baseline.json"
	ratchetFile  = "testdata/ratchet.json"
)

var (
	flagACM     = flag.String("acm", "", "absolute path of the acm binary to grade (default: build the working tree)")
	flagRecord  = flag.String("record", "", "write the result to testdata/baseline.json as the build with this name")
	flagHeldOut = flag.Bool("heldout", false, "print the numbers of the held-out split")
	flagDetail  = flag.Bool("detail", false, "print each labelled prompt of the tune split")
)

// baseline is the recorded result of an earlier build.
type baseline struct {
	Build  string                   `json:"build"`
	Splits map[string]splitBaseline `json:"splits"`
	// LatencyP95 depends on the machine. No rule reads it.
	LatencyP95 map[string]float64 `json:"latency_p95_ms_informational"`
}

type splitBaseline struct {
	Corpus  string           `json:"corpus_sha256"`
	Current recalleval.Score `json:"current"`
	Nothing recalleval.Score `json:"inject_nothing"`
	Recency recalleval.Score `json:"recency_only"`
}

// TestRecallEvaluation replays both splits through a real binary and applies the
// gate. testdata/gate.json says whether the gate is enforced.
func TestRecallEvaluation(t *testing.T) {
	gate := loadGate(t)
	path := acmBinary(t)
	result := baseline{Build: *flagRecord, Splits: make(map[string]splitBaseline)}
	latency := make(map[string][]time.Duration)
	details := make(map[string][]recalleval.ProbeResult)
	for _, split := range splits() {
		traces := replayCorpus(t, loadCorpus(t, split), path, latency)
		result.Splits[split], details[split] = scoreSplit(t, loadCorpus(t, split), traces, gate)
	}
	result.LatencyP95 = percentiles(latency, 0.95)
	if *flagRecord != "" {
		writeBaseline(t, result)
		return
	}
	recorded := readJSON[baseline](t, baselineFile)
	passed := true
	for _, split := range splits() {
		if recorded.Splits[split].Corpus != result.Splits[split].Corpus {
			t.Fatalf("the %s corpus changed after the baseline was recorded; see docs/recall-evaluation.md", split)
		}
		checks := gate.Check(recorded.Splits[split].Current, result.Splits[split].Current)
		passed = passed && recalleval.Passed(checks)
		report(t, split, result.Splits[split], details[split], checks)
	}
	t.Logf("p95 process time in ms on this machine:\n%s", encode(t, result.LatencyP95))
	judge(t, gate, passed)
	checkRatchet(t, result)
}

// checkRatchet keeps what the accepted build reached, also while the gate is not
// enforced. A pass here is no pass of the gate.
func checkRatchet(t *testing.T, result baseline) {
	t.Helper()
	recorded := readJSON[map[string]recalleval.Ratchet](t, ratchetFile)
	for _, split := range splits() {
		ratchet := recorded[split]
		if err := ratchet.Validate(); err != nil {
			t.Fatalf("%s: %s: %v", ratchetFile, split, err)
		}
		if ratchet.Corpus != result.Splits[split].Corpus {
			t.Fatalf("the %s corpus changed after the ratchet was recorded; see docs/recall-evaluation.md", split)
		}
		for _, check := range ratchet.Check(result.Splits[split].Current) {
			if !check.Pass {
				t.Errorf("recall got worse on the %s split: %s", split, check.FailureText(split == "heldout"))
			}
		}
	}
}

func judge(t *testing.T, gate recalleval.Gate, passed bool) {
	t.Helper()
	switch {
	case gate.Enforce && !passed:
		t.Error("the recall gate failed")
	case !gate.Enforce && passed:
		t.Error(`the recall gate passes now: set "enforce": true in testdata/gate.json`)
	case !gate.Enforce:
		t.Log("the recall gate fails, as expected before the improvement; it is recorded and not enforced")
	}
}

// report hides the numbers of the held-out split, because a visible number
// invites tuning on it.
func report(t *testing.T, split string, result splitBaseline, details []recalleval.ProbeResult, checks []recalleval.Check) {
	t.Helper()
	visible := split != "heldout" || *flagHeldOut
	var out strings.Builder
	for _, check := range checks {
		state := "FAIL"
		if check.Pass {
			state = "pass"
		}
		fmt.Fprintf(&out, "%s  %s", state, check.Name)
		if visible {
			fmt.Fprintf(&out, ": %s, want %s", check.Got, check.Want)
		}
		out.WriteString("\n")
	}
	if visible {
		fmt.Fprintf(&out, "\nbuild under test\n%s\ninject nothing\n%s\nrecency only\n%s",
			result.Current.Table(), result.Nothing.Table(), result.Recency.Table())
	}
	if *flagDetail && split == "tune" {
		for _, d := range details {
			fmt.Fprintf(&out, "\n%s | %s | facts %d/%d, expected misses %d/%d, items %d, useful %d, live %d, repeats %d, forbidden %d\n    %s",
				d.Scenario, d.Category, d.Score.FactsFound, d.Score.FactsNeeded, d.Score.ExpectedMissesFound, d.Score.ExpectedMisses,
				d.Score.Items, d.Score.UsefulItems, d.Score.LiveDuplicates, d.Score.Repeats, d.Score.ForbiddenShown, d.Prompt)
		}
	}
	t.Logf("split %s\n%s", split, out.String())
}

func scoreSplit(t *testing.T, corpus recalleval.Corpus, traces []recalleval.Trace, gate recalleval.Gate) (splitBaseline, []recalleval.ProbeResult) {
	t.Helper()
	digest, err := corpus.Digest()
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := recalleval.NewEvaluator(traces, gate.PromptBudgetChars)
	if err != nil {
		t.Fatal(err)
	}
	current, details := evaluator.Score(recalleval.Recorded)
	nothing, _ := evaluator.Score(recalleval.Nothing)
	recency, _ := evaluator.Score(recalleval.Recency)
	requireReachable(t, gate, current, evaluator)
	return splitBaseline{Corpus: digest, Current: current, Nothing: nothing, Recency: recency}, details
}

// requireReachable proves that the corpus lets a perfect build pass the gate and
// that silence does not pass it.
func requireReachable(t *testing.T, gate recalleval.Gate, current recalleval.Score, evaluator *recalleval.Evaluator) {
	t.Helper()
	for name, test := range map[string]struct {
		policy recalleval.Policy
		pass   bool
	}{"oracle": {oracle(), true}, "nothing": {recalleval.Nothing, false}} {
		score, _ := evaluator.Score(test.policy)
		// A perfect build cannot beat a perfect baseline, so the comparison stops
		// when the build under test reaches it.
		total := current.Total()
		perfect := total.FactsFound == total.FactsNeeded || total.UsefulItems == total.Items
		if checks := gate.Check(current, score); !perfect && recalleval.Passed(checks) != test.pass {
			t.Errorf("policy %s: passed = %v, want %v: %+v", name, !test.pass, test.pass, checks)
		}
	}
}

// oracle knows the labels. It shows each needed line once in a context window.
func oracle() recalleval.Policy {
	type key struct {
		scenario, line string
		epoch          int
	}
	shown := make(map[key]bool)
	return func(trace recalleval.Trace, moment recalleval.Moment) recalleval.Delivery {
		if moment.Probe == nil || moment.Probe.ExpectedMiss != "" {
			return recalleval.Delivery{}
		}
		var out []string
		for _, fact := range moment.Probe.Need {
			line := lineWith(trace, moment.Known, trace.Scenario.Facts[fact][0])
			at := key{trace.Scenario.ID, line, moment.Epoch}
			if !shown[at] {
				out = append(out, line)
				shown[at] = true
			}
		}
		return recalleval.Delivery{Recall: strings.Join(out, "\n")}
	}
}

func lineWith(trace recalleval.Trace, known int, phrase string) string {
	for _, message := range trace.Messages[:known] {
		for line := range strings.SplitSeq(strings.ReplaceAll(message.Text, `\n`, "\n"), "\n") {
			if strings.Contains(strings.ToLower(line), strings.ToLower(phrase)) {
				return line
			}
		}
	}
	return ""
}

func replayCorpus(t *testing.T, corpus recalleval.Corpus, path string, latency map[string][]time.Duration) []recalleval.Trace {
	t.Helper()
	traces := make([]recalleval.Trace, len(corpus.Scenarios))
	slots := make(chan struct{}, maxParallel)
	var mu sync.Mutex
	t.Run(corpus.Split, func(t *testing.T) {
		for i, scenario := range corpus.Scenarios {
			t.Run(scenario.ID, func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				trace, err := replay(scenario, binary{path: path, dir: t.TempDir(), mu: &mu, latency: latency})
				if err != nil {
					t.Fatal(err)
				}
				traces[i] = trace
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	return traces
}

func acmBinary(t *testing.T) string {
	t.Helper()
	if *flagACM != "" {
		return *flagACM
	}
	path := filepath.Join(t.TempDir(), "acm")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	ctx, cancel := context.WithTimeout(t.Context(), buildTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, "go", "build", "-o", path, "../../cmd/acm").CombinedOutput()
	if err != nil {
		t.Fatalf("build acm: %v\n%s", err, output)
	}
	return path
}

// percentiles returns milliseconds with one decimal for each event.
func percentiles(latency map[string][]time.Duration, share float64) map[string]float64 {
	out := make(map[string]float64, len(latency))
	for event, values := range latency {
		slices.Sort(values)
		at := min(int(share*float64(len(values))), len(values)-1)
		out[event] = float64(values[at].Round(100*time.Microsecond)) / float64(time.Millisecond)
	}
	return out
}

func splits() []string { return []string{"tune", "heldout"} }

func loadCorpus(t *testing.T, split string) recalleval.Corpus {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", split+".json"))
	if err != nil {
		t.Fatal(err)
	}
	corpus, err := recalleval.DecodeCorpus(content)
	if err != nil {
		t.Fatalf("%s: %v", split, err)
	}
	return corpus
}

func loadGate(t *testing.T) recalleval.Gate {
	t.Helper()
	gate := readJSON[recalleval.Gate](t, "testdata/gate.json")
	if err := gate.Validate(); err != nil {
		t.Fatal(err)
	}
	return gate
}

func readJSON[T any](t *testing.T, path string) T {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return value
}

func encode(t *testing.T, value any) string {
	t.Helper()
	content, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(content) + "\n"
}

func writeBaseline(t *testing.T, result baseline) {
	t.Helper()
	if err := os.WriteFile(baselineFile, []byte(encode(t, result)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("recorded %s as %s", baselineFile, result.Build)
}
