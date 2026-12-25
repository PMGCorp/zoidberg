//go:build !unix

package cli

import (
	"context"
	"errors"
	"os"
	"time"
)

func watchScreen(context.Context, *os.File, *os.File, *view, *runReader, time.Duration) error {
	return withCode(ExitUsage, errors.New("runs watch isn't available on this system: use runs and runs show"))
}
