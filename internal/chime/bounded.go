package chime

import "context"

// bounded runs call, which may hang and can't be stopped (an OS call into
// an audio driver), on its own goroutine, and returns its error, or
// ctx's once ctx is done first. A call given up on goes on alone, holding
// what it references, until it returns, if ever.
func bounded(ctx context.Context, call func() error) error {
	done := make(chan error, 1) // the call never blocks on sending
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
