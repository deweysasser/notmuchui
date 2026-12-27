package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/deweysasser/notmuchui/program"
	"github.com/rs/zerolog/log"
)

func main() {
	os.Exit(run())
}

// run returns the exit code, so that its deferred calls run before os.Exit.
func run() int {
	var options program.Options

	kongContext, err := options.Parse(os.Args[1:])

	if err != nil {
		fmt.Println(err)
		return 1
	}

	// Put the default logger in the background context so that it's available everywhere
	ctx := log.Logger.WithContext(context.Background())

	// Ctrl-C or SIGTERM ends the context, and the program finishes what is under way; a second Ctrl-C ends it at once
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)

	// Make sure the background context is accessible everywhere
	kongContext.BindTo(ctx, (*context.Context)(nil))

	// And make sure it's a binding as well
	kongContext.Bind(log.Logger)

	// And just in case anyone needs access to the full program options, bind those too
	kongContext.Bind(options)

	// This ends up calling options.Run()
	if err := kongContext.Run(&options); err != nil {
		log.Err(err).Msg("Program failed")
		return 1
	}
	return 0
}
