package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
)

// grepResult is the --json shape: message hits and summary hits side by side.
type grepResult struct {
	Messages  []core.SearchHit  `json:"messages"`
	Summaries []core.SummaryHit `json:"summaries"`
}

type grepOptions struct {
	conversation string
	limit        int
	substr       bool
	noSummaries  bool
	asJSON       bool
}

func newGrepCmd(a *app) *cobra.Command {
	options := &grepOptions{}
	cmd := &cobra.Command{
		Use:     "grep <query>",
		GroupID: groupRetrieval,
		Short:   "Search the lossless message history and the summary DAG",
		Long: "Searches stored message content across the whole project history, plus the\n" +
			"summary DAG (so compacted spans are findable too; skip them with\n" +
			"--no-summaries). By default it runs a full-text (FTS5) match ranked by\n" +
			"relevance; --substr does a case-insensitive literal substring scan. Restrict\n" +
			"to one conversation with --conversation. Each result line begins with an id:\n" +
			"pass msg_ ids to 'acm describe' and sum_ ids to 'acm expand'. This is a\n" +
			"drill-down command the agent runs via its shell tool.",
		Example: `  acm grep "exponential backoff"
  acm grep --substr "TODO(" --limit 50
  acm grep auth --conversation conv_1a2b3c --json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return options.run(cmd, a, joinArgs(args))
		},
	}
	cmd.Flags().StringVar(&options.conversation, "conversation", "", "limit search to a conversation ID")
	cmd.Flags().IntVar(&options.limit, "limit", 20, "maximum number of hits per kind")
	cmd.Flags().BoolVar(&options.substr, "substr", false, "literal case-insensitive substring search instead of FTS")
	cmd.Flags().BoolVar(&options.noSummaries, "no-summaries", false, "search messages only, skip the summary DAG")
	cmd.Flags().BoolVar(&options.asJSON, "json", false, "emit hits as JSON")
	return cmd
}

func (options *grepOptions) run(cmd *cobra.Command, a *app, text string) error {
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	query := core.SearchQuery{
		Text: text, Mode: core.SearchFTS,
		ConversationID: options.conversation, Limit: options.limit,
	}
	if options.substr {
		query.Mode = core.SearchSubstr
	}
	var result grepResult
	if result.Messages, err = sq.SearchMessages(ctx, query); err != nil {
		return err
	}
	if !options.noSummaries {
		if result.Summaries, err = sq.SearchSummaries(ctx, query); err != nil {
			return err
		}
	}
	if options.asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	}
	printGrepResult(cmd.OutOrStdout(), result)
	return nil
}

func printGrepResult(out io.Writer, result grepResult) {
	if len(result.Messages) == 0 && len(result.Summaries) == 0 {
		fmt.Fprintln(out, "no matches")
		return
	}
	for _, h := range result.Messages {
		fmt.Fprintf(out, "%s  [%s seq=%d %s]  %s\n",
			h.Message.ID, h.Message.ConversationID, h.Message.Seq, agents.Speaker(h.Message), strings.ReplaceAll(h.Snippet, "\n", " "))
	}
	for _, h := range result.Summaries {
		fmt.Fprintf(out, "%s  [%s depth=%d covers seq %d-%d]  %s\n",
			h.Summary.ID, h.Summary.ConversationID, h.Summary.Depth,
			h.Summary.EarliestSeq, h.Summary.LatestSeq, strings.ReplaceAll(h.Snippet, "\n", " "))
	}
}
