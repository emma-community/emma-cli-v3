package cli

import (
	"context"
	"os"

	"github.com/emma-community/emma-cli-v3/internal/cmdutil"
)

// Inert declaration so that the tests compile against the old behaviour (a
// signal cancels the context, with no cause). The fix commit replaces this file.
func runWithSignals(args []string, streams *cmdutil.IOStreams, getenv func(string) string,
	notify func(chan<- os.Signal, ...os.Signal), stop func(chan<- os.Signal),
) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan os.Signal, 1)
	notify(ch, os.Interrupt)
	defer stop(ch)
	go func() {
		select {
		case <-ch:
			cancel()
		case <-ctx.Done():
		}
	}()
	return Run(ctx, args, streams, getenv)
}
