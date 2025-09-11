package gofsx_test

import (
	"context"
	"errors"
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
	args := m.Called(ctx, path)
	return args.Get(0).([]byte), args.Error(1)
}

func (m *mockedadapter[T]) Write(ctx context.Context, path string, content []byte, config *T) error {
	args := m.Called(ctx, path, content, config)
	return args.Error(0)
}

func (m *mockedadapter[T]) Delete(ctx context.Context, path string, recurse bool) error {
	args := m.Called(ctx, path, recurse)
	return args.Error(0)
}

// --- tests ---

type DummyConfig struct {
	Flag bool
}

func TestCopyBetweenAdapter(t *testing.T) {
	srcPath := "foo.txt"
	dstPath := "bar.txt"
	content := []byte("hello")
	config := &DummyConfig{Flag: true}

	t.Run("should fail when both adapters are same", func(t *testing.T) {
		ctx := context.Background()
		a := new(mockedadapter[DummyConfig])
		a.On("Read", ctx, srcPath).Return(content, nil)
		a.On("Write", ctx, dstPath, content, config).Return(nil)

		err := gofsx.CopyBetweenAdapter(ctx, a, srcPath, a, dstPath, config)
		assert.EqualError(t, err, "src and dst adapters must be different (same underlying object)")
		a.AssertNotCalled(t, "Read", mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "Write", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when read fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return([]byte(nil), errors.New("read error"))
		w.On("Write", ctx, dstPath, content, config).Return(nil)

		err := gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.EqualError(t, err, "read error")
		r.AssertExpectations(t)
		w.AssertNotCalled(t, "Write", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when write fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(errors.New("write error"))

		err := gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.EqualError(t, err, "write error")
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should return error when context deadline exceeds before write", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		// Could have also used Run on write
		r.On("Read", ctx, srcPath).
			Run(func(args mock.Arguments) {
				time.Sleep(50 * time.Millisecond)
			}).
			Return([]byte("hello"), nil)
		w.On("Write", ctx, dstPath, content, config).
			Run(func(args mock.Arguments) {
				time.Sleep(60 * time.Millisecond)
			}).
			Return(nil)

		err := gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed without context deadline when no function return error", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", context.Background(), dstPath, content, config).Return(nil)

		err := gofsx.CopyBetweenAdapter(context.Background(), r, srcPath, w, dstPath, config)
		assert.Nil(t, err)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed within context deadline when no function return error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).
			Run(func(args mock.Arguments) {
				time.Sleep(10 * time.Millisecond)
			}).
			Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(nil)

		err := gofsx.CopyBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.Nil(t, err)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})
}

func TestMoveBetweenAdapter(t *testing.T) {
	srcPath := "foo.txt"
	dstPath := "bar.txt"
	content := []byte("hello")
	config := &DummyConfig{Flag: true}

	t.Run("should fail when both adapters are same", func(t *testing.T) {
		ctx := context.Background()
		a := new(mockedadapter[DummyConfig])
		a.On("Read", ctx, srcPath).Return(content, nil)
		a.On("Write", ctx, dstPath, content, config).Return(nil)
		a.On("Delete", ctx, dstPath, false).Return(nil)

		err := gofsx.MoveBetweenAdapter(ctx, a, srcPath, a, dstPath, config)
		assert.EqualError(t, err, "src and dst adapters must be different (same underlying object)")
		a.AssertNotCalled(t, "Read", mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "Write", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		a.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when copy fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return([]byte(nil), errors.New("read error"))
		w.On("Write", ctx, dstPath, content, config).Return(nil)

		err := gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.EqualError(t, err, "read error")
		r.AssertExpectations(t)
		w.AssertNotCalled(t, "Write", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		r.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
		w.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("should return error when delete fails", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(nil)
		r.On("Delete", ctx, dstPath, false).Return(errors.New("delete error"))

		err := gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.EqualError(t, err, "delete error")
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should fail when context deadline exceeds before delete", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(nil)
		r.On("Delete", ctx, dstPath, false).Run(func(args mock.Arguments) {
			time.Sleep(500 * time.Millisecond)
		}).Return(nil)

		err := gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed without context deadline when no function return error", func(t *testing.T) {
		ctx := context.Background()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(nil)
		r.On("Delete", ctx, dstPath, false).Return(nil)

		err := gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.Nil(t, err)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})

	t.Run("should succeed within context deadline when no function return error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		r := new(mockedadapter[DummyConfig])
		w := new(mockedadapter[DummyConfig])
		r.On("Read", ctx, srcPath).Return(content, nil)
		w.On("Write", ctx, dstPath, content, config).Return(nil)
		r.On("Delete", ctx, dstPath, false).Return(nil)

		err := gofsx.MoveBetweenAdapter(ctx, r, srcPath, w, dstPath, config)
		assert.Nil(t, err)
		r.AssertExpectations(t)
		w.AssertExpectations(t)
	})
}
