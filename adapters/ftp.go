package adapters

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	p "path"
	"slices"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"
	"github.com/jlaffaye/ftp"
)

//goland:noinspection SpellCheckingInspection
type ftpadapter struct {
	uri *url.URL
}

type FTPWriteConfig struct {
	Append bool
}

func getFtpClient(ctx context.Context, parsedUrl *url.URL) (*ftp.ServerConn, error) {
	conn, err := ftp.Dial(parsedUrl.Host, ftp.DialWithContext(ctx))
	if err != nil {
		return nil, err
	} else if parsedUrl.User != nil {
		username := parsedUrl.User.Username()
		password, _ := parsedUrl.User.Password()

		if err := conn.Login(username, password); err != nil {
			return nil, err
		}
	}
	return conn, nil
}

func ensureFtpDirectory(client *ftp.ServerConn, filePath string) error {
	parentDir := p.Dir(filePath)
	dirStack := make([]string, 0, strings.Count(parentDir, "/")+1)

	for parentDir != "." && parentDir != "/" && parentDir != "" {
		dirStack = slices.Insert(dirStack, 0, parentDir)
		parentDir = p.Dir(parentDir)
	}
	for _, dirPath := range dirStack {
		_ = client.MakeDir(dirPath)
	}
	return nil
}

// NewFTPAdapter creates a new FTP adapter instance using the provided context and URI.
//
// The function parses the URI, validates the scheme, and attempts to establish a connection
// to the FTP server. It performs the connection and login in a goroutine, sending any errors
// encountered to an error channel. If the connection is successful, the FTP client is closed
// immediately after the check.
//
// Returns a new ftpadapter instance if successful, or an error if the URI is invalid or the
// connection/login fails.
//
// Parameters:
//   - ctx: Context for cancellation and timeout control.
//   - uri: FTP URI string (e.g., "ftp://user:pass@host:port/path").
//
// Returns:
//   - FTPAdapter: The initialized adapter instance.
//   - error: Any error encountered during initialization.
func NewFTPAdapter(ctx context.Context, uri string) (FTPAdapter, error) {
	parsedUrl, err := url.Parse(uri)
	if err != nil {
		return nil, err
	} else if parsedUrl.Scheme != "ftp" {
		return nil, errors.New("scheme should be set to ftp")
	}

	errChan := makeErrChan()
	go func() {
		defer close(errChan)

		client, err := getFtpClient(ctx, parsedUrl)
		errChan <- err
		if client != nil {
			_ = client.Quit()
		}
	}()

	if err := waitForErr(ctx, errChan); err != nil {
		return nil, err
	} else {
		return &ftpadapter{parsedUrl}, nil
	}
}

func (a *ftpadapter) ComputeChecksum(ctx context.Context, path string, hasher hash.Hash) (string, error) {
	if hasher == nil {
		hasher = md5.New()
	}

	hashChan, errChan := makeValueErrChans[string]()

	go func() {
		reader, err := a.ReadStream(ctx, path)
		if err != nil {
			errChan <- err
			return
		}
		defer func(reader io.ReadCloser) {
			_ = reader.Close()
		}(reader)

		// TODO: Find a way to mock the reader to return error
		if _, err := io.Copy(hasher, reader); err != nil { //coverage:ignore
			errChan <- err
		} else {
			hashChan <- hex.EncodeToString(hasher.Sum(nil))
		}
	}()

	return waitForValueOrErr(ctx, hashChan, errChan)

}

func (a *ftpadapter) Copy(ctx context.Context, sourcePath string, destPath string) error {
	reader, err := a.ReadStream(ctx, sourcePath)
	if err != nil {
		return err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	return a.WriteStream(ctx, destPath, reader, nil)
}

func (a *ftpadapter) Delete(ctx context.Context, path string, recurse bool) error {
	errChan := makeErrChan()
	go func() {
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		if recurse {
			errChan <- client.RemoveDirRecur(path)
		} else {
			errChan <- client.Delete(path)
		}
	}()

	return waitForErr(ctx, errChan)
}

func (a *ftpadapter) Exists(ctx context.Context, path string) (bool, error) {
	existsChan, errChan := makeValueErrChans[bool]()

	go func() {
		defer close(existsChan)
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		_, err = client.GetEntry(path)
		if err == nil {
			existsChan <- true
			return
		}

		netErr := new(textproto.Error)
		if !errors.As(err, &netErr) || netErr.Code != 550 {
			errChan <- err
		} else {
			existsChan <- false
		}
	}()

	return waitForValueOrErr(ctx, existsChan, errChan)
}

func (a *ftpadapter) GetClient() *ftp.ServerConn {
	client, _ := getFtpClient(context.Background(), a.uri)
	return client
}

func (a *ftpadapter) GetPublicUrl(_ context.Context, _ string, _ any) (*url.URL, http.Header, error) {
	return nil, nil, errors.ErrUnsupported
}

func (a *ftpadapter) GetTemporaryUrl(_ context.Context, _ string, _ any) (*url.URL, http.Header, error) {
	return nil, nil, errors.ErrUnsupported
}

func (a *ftpadapter) LastModified(ctx context.Context, path string) (*time.Time, error) {
	modTimeChan, errChan := makeValueErrChans[*time.Time]()

	go func() {
		defer close(modTimeChan)
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		modTime, err := client.GetTime(path)
		if err != nil {
			errChan <- err
		} else {
			modTimeChan <- &modTime
		}
	}()

	return waitForValueOrErr(ctx, modTimeChan, errChan)
}

func (a *ftpadapter) ListContents(ctx context.Context, path string, recurse bool) ([]string, error) {
	filesChan, errChan := makeValueErrChans[[]string]()
	go func() {
		defer close(filesChan)
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		entries, err := client.List(path)
		if err != nil {
			errChan <- err
		} else {
			files := make([]string, 0)

			for _, entry := range entries {
				// Do not include symlinks or dot directories
				if entry.Type == ftp.EntryTypeLink || entry.Name == "." || entry.Name == ".." {
					continue
				}

				entryPath := p.Join(path, entry.Name)
				if entry.Type == ftp.EntryTypeFolder && recurse {
					// At max this will return context deadline exceeds
					// FIXME: If other scenarios could trigger different errors, implement them and add tests.
					filesInDir, _ := a.ListContents(ctx, entryPath+"/", recurse)
					files = append(files, filesInDir...)
				} else {
					files = append(files, entryPath)
				}
			}

			filesChan <- files
		}
	}()

	return waitForValueOrErr(ctx, filesChan, errChan)
}

func (a *ftpadapter) MimeType(ctx context.Context, path string) (string, error) {
	reader, err := a.ReadStream(ctx, path)
	if err != nil {
		return "", err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	if mimeType, err := mimetype.DetectReader(reader); err != nil {
		return "", err
	} else {
		return mimeType.String(), nil
	}
}

func (a *ftpadapter) Move(ctx context.Context, sourcePath string, destPath string) error {
	errChan := makeErrChan()
	go func() {
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		// TODO: Add test case for this
		if err := ensureFtpDirectory(client, destPath); err != nil {
			errChan <- err
		} else {
			errChan <- client.Rename(sourcePath, destPath)
		}
	}()

	return waitForErr(ctx, errChan)
}

func (a *ftpadapter) Read(ctx context.Context, path string) ([]byte, error) {
	reader, err := a.ReadStream(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func(reader io.ReadCloser) {
		_ = reader.Close()
	}(reader)

	if content, err := io.ReadAll(reader); err != nil {
		return nil, err
	} else {
		return content, err
	}
}

func (a *ftpadapter) ReadStream(ctx context.Context, path string) (io.ReadCloser, error) {
	readerChan, errChan := makeValueErrChans[io.ReadCloser]()

	go func() {
		defer close(readerChan)
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		if reader, err := client.Retr(path); err != nil {
			errChan <- err
		} else {
			readerChan <- reader
		}
	}()

	return waitForValueOrErr(ctx, readerChan, errChan)
}

func (a *ftpadapter) SetVisibility(_ context.Context, _ string, _ VisibilityMode) error {
	return errors.ErrUnsupported
}

func (a *ftpadapter) Size(ctx context.Context, path string) (uint, error) {
	sizeChan, errChan := makeValueErrChans[uint]()

	go func() {
		defer close(sizeChan)
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		size, err := client.FileSize(path)
		if err != nil {
			errChan <- err
		} else {
			sizeChan <- uint(size)
		}
	}()

	return waitForValueOrErr(ctx, sizeChan, errChan)
}

func (a *ftpadapter) Visibility(_ context.Context, _ string) (VisibilityMode, error) {
	return "", errors.ErrUnsupported
}

func (a *ftpadapter) Write(ctx context.Context, path string, content []byte, config *FTPWriteConfig) error {
	return a.WriteStream(ctx, path, bytes.NewBuffer(content), config)
}

func (a *ftpadapter) WriteStream(ctx context.Context, path string, stream io.Reader, config *FTPWriteConfig) error {
	if stream == nil {
		return ErrNilReader
	}
	if config == nil {
		config = &FTPWriteConfig{Append: false}
	}
	errChan := makeErrChan()

	go func() {
		defer close(errChan)

		client, err := getFtpClient(ctx, a.uri)
		if err != nil {
			errChan <- err
			return
		}
		defer func(client *ftp.ServerConn) {
			_ = client.Quit()
		}(client)

		// TODO: Add test case for this
		if err := ensureFtpDirectory(client, path); err != nil {
			errChan <- err
		} else if config.Append {
			errChan <- client.Append(path, stream)
		} else {
			errChan <- client.Stor(path, stream)
		}
	}()

	return waitForErr(ctx, errChan)
}
