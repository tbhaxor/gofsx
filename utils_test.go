package gofsx_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"gitlab.com/tbhaxor/gofsx"
)

type mockedadapter[T any] struct {
	mock.Mock
}

func (m *mockedadapter[T]) Read(ctx context.Context, path string) ([]byte, error) {
	reader, err := m.ReadStream(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	if content, err := io.ReadAll(reader); err != nil {
		return nil, err
	} else {
		return content, nil
	}
}

func (m *mockedadapter[T]) ReadStream(ctx context.Context, path string) (io.ReadCloser, error) {
	args := m.Called(ctx, path)

	if v, ok := args.Get(0).(io.ReadCloser); ok {
		return v, nil
	} else {
		return nil, args.Error(1)

	}
}

func (m *mockedadapter[T]) Write(ctx context.Context, path string, content []byte, config *T) error {
	return m.WriteStream(ctx, path, bytes.NewBuffer(content), config)
}

func (m *mockedadapter[T]) WriteStream(ctx context.Context, path string, stream io.Reader, config *T) error {
	args := m.Called(ctx, path, stream, config)
	return args.Error(0)
}

func (m *mockedadapter[T]) Delete(ctx context.Context, path string, recurse bool) error {
	args := m.Called(ctx, path, recurse)
	return args.Error(0)
}

type DummyConfig struct {
	Flag bool
}

func TestCopyBetweenAdapter(t *testing.T) {
	srcPath := "foo.txt"
	dstPath := "bar.txt"
	config := &DummyConfig{Flag: true}

	t.Run("should fail when both adapters are same", func(t *testing.T) {
		ctx := context.Background()
		a := new(mockedadapter[DummyConfig])
		a.On("ReadStream", ctx, srcPath).Return(io.NopCloser(bytes.NewBufferString("hello")), nil)
		a.On("WriteStream", ctx, dstPath, bytes.NewBufferString("hello"), config).Return(nil)

		assert.EqualError(t, gofsx.CopyBetweenAdapter(ctx, a, srcPath, a, dstPath, config), "src and dst adapters must be different (same underlying object)")
		a.AssertNotCalled(t, "ReadStream", mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "WriteStream", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when read fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("ReadStream", ctx, srcPath).Return(nil, errors.New("read error"))
		w.On("WriteStream", ctx, dstPath, bytes.NewBufferString("hello"), config).Return(nil)

		assert.EqualError(t, gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config), "read error")
		r.AssertExpectations(t)
		w.AssertNotCalled(t, "WriteStream", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when write fails", func(t *testing.T) {

		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(errors.New("write error"))

		assert.EqualError(t, gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config), "write error")
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should return error when context deadline exceeds before write", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		// Could have also used Run on write
		r.On("ReadStream", ctx, srcPath).
			Run(func(args mock.Arguments) {
				time.Sleep(50 * time.Millisecond)
			}).
			Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).
			Run(func(args mock.Arguments) {
				time.Sleep(60 * time.Millisecond)
			}).
			Return(nil)

		assert.ErrorIs(t, gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config), context.DeadlineExceeded)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed without context deadline when no function return error", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		w.On("WriteStream", context.Background(), dstPath, bufReader, config).Return(nil)

		assert.Empty(t, gofsx.CopyBetweenAdapter(context.Background(), r, srcPath, w, dstPath, config))
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed within context deadline when no function return error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).
			Run(func(args mock.Arguments) {
				time.Sleep(10 * time.Millisecond)
			}).
			Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)

		assert.Empty(t, gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config))
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})
}

func TestMoveBetweenAdapter(t *testing.T) {
	srcPath := "foo.txt"
	dstPath := "bar.txt"
	config := &DummyConfig{Flag: true}

	t.Run("should fail when both adapters are same", func(t *testing.T) {
		ctx := context.Background()
		a := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		a.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		a.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)
		a.On("Delete", ctx, dstPath, false).Return(nil)

		assert.EqualError(t, gofsx.MoveBetweenAdapter(ctx, a, srcPath, a, dstPath, config), "src and dst adapters must be different (same underlying object)")
		a.AssertNotCalled(t, "ReadStream", mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "WriteStream", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when copy fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("ReadStream", ctx, srcPath).Return(nil, errors.New("read error"))
		r.On("Delete", ctx, srcPath, false).Return(nil)
		w.On("WriteStream", ctx, dstPath, mock.AnythingOfType("io.Reader"), config).Return(nil)

		assert.EqualError(t, gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config), "read error")
		r.AssertCalled(t, "ReadStream", ctx, srcPath)
		r.AssertNotCalled(t, "Delete", ctx, srcPath, false)
		w.AssertNotCalled(t, "WriteStream", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when delete fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		r.On("Delete", ctx, srcPath, false).Return(errors.New("delete error"))
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)

		assert.EqualError(t, gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config), "delete error")
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should fail when context deadline exceeds before delete", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)
		r.On("Delete", ctx, srcPath, false).Run(func(args mock.Arguments) {
			time.Sleep(500 * time.Millisecond)
		}).Return(nil)

		assert.ErrorIs(t, gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config), context.DeadlineExceeded)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed without context deadline when no function return error", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)
		r.On("Delete", ctx, srcPath, false).Return(nil)

		assert.Empty(t, gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config))
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed within context deadline when no function return error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		bufReader := io.NopCloser(bytes.NewBufferString("hello"))
		r.On("ReadStream", ctx, srcPath).Return(bufReader, nil)
		w.On("WriteStream", ctx, dstPath, bufReader, config).Return(nil)
		r.On("Delete", ctx, srcPath, false).Return(nil)

		assert.Nil(t, gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config))
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})
}
