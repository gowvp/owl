package app

import (
	"context"

	"github.com/gowvp/go-zlmediakit/mediaserver"
)

// startGoZLM keeps the running engine under the application's context. The
// operation context may cancel startup, but not a successfully started engine.
func startGoZLM(appCtx, operationCtx context.Context, options mediaserver.Options) (*mediaserver.Server, error) {
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	runCtx, stopRuntime := context.WithCancel(appCtx)
	stopStartup := context.AfterFunc(operationCtx, stopRuntime)
	server, err := mediaserver.Start(runCtx, options)
	if err != nil {
		stopStartup()
		stopRuntime()
		return nil, err
	}
	if !stopStartup() || operationCtx.Err() != nil {
		stopRuntime()
		_ = server.Close() // Wait for port release before the caller attempts rollback.
		return nil, operationCtx.Err()
	}
	go func() {
		_ = server.Wait()
		stopRuntime() // Release the derived context also on an explicit engine switch.
	}()
	return server, nil
}
