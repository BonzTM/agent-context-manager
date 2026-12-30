package summarize

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestCLISummarizerUsesRunnerOutput(t *testing.T) {
	var gotStdin string
	runner := func(_ context.Context, _ []string, stdin string) (string, error) {
		gotStdin = stdin
		return "  THE SUMMARY  ", nil
	}
	s := Claude(runner, Deterministic{}) // prompt on stdin
	out, err := s.Summarize(context.Background(), core.SummarizeInput{
		Kind: core.SummaryLeaf, Sources: userSources("alpha beta", "gamma"), TargetTokens: 50,
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	want := core.SummaryProvenance{Summarizer: core.SummarizerClaude, Model: ClaudeModel, Quality: core.QualityModel}
	if out.Text != "THE SUMMARY" || out.SummaryProvenance != want || out.FallbackReason != "" {
		t.Fatalf("out = %+v, want trimmed runner output from the model", out)
	}
	if !strings.Contains(gotStdin, "alpha beta") {
		t.Fatalf("runner stdin did not include source text: %q", gotStdin)
	}
}

func TestCLISummarizerFallsBackOnError(t *testing.T) {
	runner := func(_ context.Context, _ []string, _ string) (string, error) {
		return "", errors.New("binary not found")
	}
	s := Codex(runner, Deterministic{})
	out, err := s.Summarize(context.Background(), core.SummarizeInput{
		Kind: core.SummaryLeaf, Sources: userSources("alpha", "beta"), TargetTokens: 50,
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	// Deterministic fallback produces a structured digest.
	if !strings.Contains(out.Text, "leaf summary") {
		t.Fatalf("expected deterministic fallback, got %q", out.Text)
	}
	if out.Summarizer != core.SummarizerDeterministic || out.Model != "" || !strings.Contains(out.FallbackReason, "binary not found") {
		t.Fatalf("fallback is not visible in the result: %+v", out)
	}
}

func TestCLISummarizerFallsBackOnEmpty(t *testing.T) {
	runner := func(_ context.Context, _ []string, _ string) (string, error) {
		return "   ", nil
	}
	s := NewCLISummarizer("x", "m", []string{"x"}, runner, Deterministic{})
	out, err := s.Summarize(context.Background(), core.SummarizeInput{
		Kind: core.SummaryCondensed, Sources: userSources("a"), TargetTokens: 10,
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if out.Text == "" || out.FallbackReason == "" {
		t.Fatalf("expected a reported fallback, got %+v", out)
	}
}

func TestAnswerUsesRunnerOutput(t *testing.T) {
	var gotPrompt string
	runner := func(_ context.Context, _ []string, stdin string) (string, error) {
		gotPrompt = stdin
		return "  because sqlite is zero-infrastructure [msg_abc]  ", nil
	}
	s := Claude(runner, Deterministic{})
	out, err := s.Answer(context.Background(), "why sqlite?",
		[]string{"[msg_abc seq=1 user] we want zero infrastructure"}, 500)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if out != "because sqlite is zero-infrastructure [msg_abc]" {
		t.Fatalf("out = %q, want trimmed runner output", out)
	}
	for _, want := range []string{"why sqlite?", "msg_abc", "500 tokens", "Cite the message ids"} {
		if !strings.Contains(gotPrompt, want) {
			t.Errorf("answer prompt missing %q:\n%s", want, gotPrompt)
		}
	}
}

func TestAnswerErrorsPropagate(t *testing.T) {
	s := Codex(func(_ context.Context, _ []string, _ string) (string, error) {
		return "", errors.New("binary not found")
	}, Deterministic{})
	if _, err := s.Answer(context.Background(), "q", []string{"src"}, 100); err == nil {
		t.Fatal("expected error to propagate (no deterministic fallback for answers)")
	}

	empty := NewCLISummarizer("x", "m", []string{"x"}, func(_ context.Context, _ []string, _ string) (string, error) {
		return "   ", nil
	}, Deterministic{})
	if _, err := empty.Answer(context.Background(), "q", []string{"src"}, 100); err == nil {
		t.Fatal("expected empty model output to be an error")
	}
}

func TestExecRunnerTimesOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group timeout assertion uses a POSIX shell")
	}
	started := time.Now()
	_, err := execRunner(context.Background(), []string{"sh", "-c", "sleep 10"}, "", execLimits{timeout: 20 * time.Millisecond, maxOutput: 1024})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("timeout returned after %s, want under 1s", elapsed)
	}
}

func userSources(contents ...string) []core.SummarySource {
	sources := make([]core.SummarySource, len(contents))
	for i, content := range contents {
		sources[i] = core.SummarySource{Role: core.RoleUser, Content: content}
	}
	return sources
}

func TestCLISummarizerDoesNotFallBackAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := Claude(func(context.Context, []string, string) (string, error) {
		cancel()
		return "", errors.New("killed")
	}, Deterministic{})
	if _, err := s.Summarize(ctx, core.SummarizeInput{Sources: userSources("alpha")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestCLISummarizerRestoresDroppedDirectives(t *testing.T) {
	const kept, dropped = "Always run the linter.", "Always push to a branch."
	s := Claude(func(context.Context, []string, string) (string, error) {
		return "The user said: Always run  the linter. Work goes on.", nil
	}, Deterministic{})
	out, err := s.Summarize(context.Background(), core.SummarizeInput{
		Kind: core.SummaryLeaf, Sources: userSources(kept + " " + dropped), TargetTokens: 400,
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if !strings.Contains(out.Text, "- user directive: "+dropped) || strings.Contains(out.Text, "directive: "+kept) {
		t.Fatalf("directives not restored exactly once: %q", out.Text)
	}
}

func TestPromptStaysBoundedAndKeepsDirectives(t *testing.T) {
	const rule = "Never edit generated files."
	sources := make([]core.SummarySource, 0, 101)
	sources = append(sources, core.SummarySource{Role: core.RoleUser, Content: rule})
	for range 100 {
		sources = append(sources, core.SummarySource{Role: core.RoleTool, ToolName: "Bash", Content: strings.Repeat("bulk output line\n", 1000)})
	}
	prompt := buildPrompt(core.SummarizeInput{Kind: core.SummaryCondensed, Depth: 2, Sources: sources, TargetTokens: 1000})
	if tokens := countTokens(prompt); tokens > maxPromptTokens+500 {
		t.Fatalf("prompt = %d tokens, want at most about %d", tokens, maxPromptTokens)
	}
	if !strings.Contains(prompt, rule) {
		t.Fatal("bounded prompt lost the user directive")
	}
}
