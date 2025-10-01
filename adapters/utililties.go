package adapters

import (
	"context"
	"math/rand"
)

// randomString generates a random alphanumeric string of the given length.
// Useful for generating temporary file names, keys, etc.
func randomString(length int) string {
	charset := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	for i := range b {
		b[i] = charset[rand.Intn(len(charset))]
	}
	return string(b)
}

// makeValueErrChans creates a value channel and an error channel for type T.
// Used for concurrent operations that may return either a value or an error.
func makeValueErrChans[T any]() (v chan T, err chan error) {
	v = make(chan T, 1)
	err = make(chan error, 1)
	return
}

// makeErrChan creates a buffered error channel.
// Useful for goroutines that need to report errors asynchronously.
func makeErrChan() (err chan error) {
	err = make(chan error, 1)
	return
}

// waitForValueOrErr waits for either a value of type T or an error from their respective channels.
// If the context is cancelled, returns ctx.Err().
func waitForValueOrErr[T any](ctx context.Context, tChan chan T, errChan chan error) (v T, err error) {
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case e := <-errChan:
		err = e
	case t := <-tChan:
		v = t
	}
	return
}

// waitForErr waits for an error from the error channel or for the context to be cancelled.
// Returns the error or ctx.Err().
func waitForErr(ctx context.Context, errChan chan error) (err error) {
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case e := <-errChan:
		err = e
	}
	return
}

// validateVisibilityMode checks whether the provided VisibilityMode is valid.
//
// It returns true if `vis` is either VisibilityPublic or VisibilityPrivate,
// and false otherwise. This ensures that only supported visibility modes are
// accepted for further processing.
//
// Parameters:
//   - vis: The visibility mode to validate.
//
// Returns:
//   - bool: true if `vis` is valid, false otherwise.
func validateVisibilityMode(vis VisibilityMode) bool {
	switch vis {
	case VisibilityPublic, VisibilityPrivate:
		return true
	default:
		return false
	}
}
