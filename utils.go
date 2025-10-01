package gofsx

import (
	"context"
	"errors"
	"io"
	"reflect"

	"gitlab.com/tbhaxor/gofsx/adapters"
)

// CopyBetweenAdapter copies a file from one adapter to another, possibly with different write config types.
//
// src: the source adapter, must implement Readable (i.e., have a Read method)
// srcPath: the path to the file in the source adapter
// dst: the destination adapter, must implement Writable[DstWriteConfig]
// dstPath: the path to write the file to in the destination adapter
// config: the write configuration for the destination adapter
//
// The function reads the file from src, then writes it to dst. It is safe for use with different adapter types.
func CopyBetweenAdapter[DstWriteConfig any](ctx context.Context, src adapters.Readable, srcPath string, dst adapters.Writable[DstWriteConfig], dstPath string, config *DstWriteConfig) error {
	// src and dst must be different adapters by identity, not just interface
	srcPtr := reflect.ValueOf(src).Pointer()
	dstPtr := reflect.ValueOf(dst).Pointer()
	if srcPtr != 0 && dstPtr != 0 && srcPtr == dstPtr {
		return errors.New("src and dst adapters must be different (same underlying object)")
	}

	errChan := make(chan error, 1)

	go func() {
		reader, err := src.ReadStream(ctx, srcPath)
		if err != nil {
			errChan <- err
			return
		}
		defer func(reader io.ReadCloser) {
			_ = reader.Close()
		}(reader)

		errChan <- dst.WriteStream(ctx, dstPath, reader, config)
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

// MoveBetweenAdapter moves a file from one adapter to another, possibly with different write config types.
//
// src: the source adapter, must implement Movable (i.e., have Read and Delete methods)
// srcPath: the path to the file in the source adapter
// dst: the destination adapter, must implement Writable[DstWriteConfig]
// dstPath: the path to write the file to in the destination adapter
// config: the write configuration for the destination adapter
//
// The function copies the file from src to dst, then deletes the file from src if the copy succeeds.
// This is not atomic, but is safe for use with different adapter types.
func MoveBetweenAdapter[DstWriteConfig any](ctx context.Context, src adapters.Movable, srcPath string, dst adapters.Writable[DstWriteConfig], dstPath string, config *DstWriteConfig) error {
	srcPtr := reflect.ValueOf(src).Pointer()
	dstPtr := reflect.ValueOf(dst).Pointer()
	if srcPtr != 0 && dstPtr != 0 && srcPtr == dstPtr {
		return errors.New("src and dst adapters must be different (same underlying object)")
	}

	errChan := make(chan error, 1)
	go func() {
		err := CopyBetweenAdapter(ctx, src, srcPath, dst, dstPath, config)
		if err != nil {
			errChan <- err
			return
		}
		errChan <- src.Delete(ctx, srcPath, false)
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}
