package agentcli

import (
	"context"
	"flag"

	"github.com/guilhermehto/cogitator/internal/records"
)

const defaultSearchLimit = 10

type searchReply struct {
	okHeader
	Sessions []records.SearchRow `json:"sessions"`
}

func (c CLI) bindSearch(flags *flag.FlagSet) runFunc {
	limit := flags.Int("limit", defaultSearchLimit, "most rows to return")

	return func(ctx context.Context, operands []string) (any, *failure) {
		if len(operands) == 0 {
			return nil, badArgs("sessions search takes one word or more", sessionsUsage)
		}
		if *limit < 1 {
			return nil, badArgs("--limit must be 1 or more", sessionsUsage)
		}

		sessions, tui, failed := c.loadSessions(ctx)
		if failed != nil {
			return nil, failed
		}

		found := sessions.Search(records.SearchQuery{Terms: operands, Limit: *limit})
		return searchReply{okHeader: ok(tui), Sessions: found}, nil
	}
}
